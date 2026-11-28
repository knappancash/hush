// The app's state and workflow: which items exist, which keys are loaded, and decrypting with
// age keys or a YubiKey on a background worker. The GUI renders this state and calls its
// methods.
//
// All methods and fields are used from the UI goroutine only. Work runs on one worker
// goroutine (so YubiKey touches happen one at a time) and hands results back through post.
package main

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

type State int

const (
	Locked State = iota
	Loading
	Loaded
	Failed
)

type HistoryState int

const (
	HistoryNone HistoryState = iota
	HistoryLoading
	HistoryLoaded
	HistoryFailed
)

// Item is one sops file.
type Item struct {
	Path string
	// Name relative to its folder (prefixed with the folder's name when there are several).
	Name    string
	Outline *Outline

	State     State
	Decrypted *Decrypted
	Err       string
	// ViaYubiKey: the current or last decryption attempt used the YubiKey.
	ViaYubiKey bool

	History    HistoryState
	Versions   []*Version
	HistoryErr string
}

// ToYubiKey reports whether the file is encrypted to a YubiKey (an age1yubikey1… recipient).
func (it *Item) ToYubiKey() bool {
	for _, r := range it.Outline.Recipients {
		if strings.HasPrefix(r, "age1yubikey1") {
			return true
		}
	}
	return false
}

// Folder is the item's folder part, e.g. "secrets/apps".
func (it *Item) Folder() string {
	if i := strings.LastIndex(it.Name, "/"); i >= 0 {
		return it.Name[:i]
	}
	return ""
}

// Title is the file name without extension.
func (it *Item) Title() string {
	base := filepath.Base(it.Name)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// Prompter answers the YubiKey plugin's requests. Its methods are called from the worker
// and block until the user answers; ok is false when cancelled.
type Prompter interface {
	Secret(prompt string) (value string, ok bool)
	Text(prompt string) (value string, ok bool)
	Confirm(prompt, yes, no string) (yesChosen, ok bool)
	// Cancel closes any open prompt (on lock).
	Cancel()
}

type Session struct {
	Roots    []string
	KeyFiles []string
	// YubiKeyDecryptAll sends every item the YubiKey can open to it right away.
	YubiKeyDecryptAll bool

	Items []*Item

	Unlocked bool
	// Unlocking: waiting for the YubiKey to unwrap an encrypted key file.
	Unlocking   bool
	YubiKeyOnly bool
	// Browsing: opened without keys; items are decrypted on request.
	Browsing bool
	// Error for the unlock screen.
	Error string
	// PluginMessage is the YubiKey plugin's latest message (e.g. touch request).
	PluginMessage string

	ageKeys       *Keys
	yubiKeys      *Keys
	ageRecipients map[string]bool
	cache         KeyCache
	pinMu         sync.Mutex
	pins          map[string]string
	gen           int

	jobs     chan func()
	post     func(func())
	changed  func()
	prompter Prompter
}

// NewSession starts the worker. post runs a function on the UI goroutine; changed asks the UI to
// redraw.
func NewSession(post func(func()), changed func(), p Prompter) *Session {
	s := &Session{jobs: make(chan func(), 4096), post: post, changed: changed, prompter: p, pins: map[string]string{}}
	go func() {
		for job := range s.jobs {
			job()
		}
	}()
	return s
}

// Scan finds the sops files in the folders (and locks).
func (s *Session) Scan() {
	s.Lock()
	s.Items = nil
	seen := map[string]bool{}
	for _, root := range s.Roots {
		var found []string
		findSopsFiles(root, &found)
		// Files of a folder first, then its subfolders.
		sort.Slice(found, func(a, b int) bool {
			da, db := filepath.Dir(found[a]), filepath.Dir(found[b])
			if da != db {
				return da < db
			}
			return found[a] < found[b]
		})
		prefix := ""
		if len(s.Roots) > 1 {
			prefix = filepath.Base(root) + "/"
		}
		for _, p := range found {
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				real = p
			}
			if seen[real] { // nested or repeated folders
				continue
			}
			seen[real] = true
			o, err := ReadOutline(p)
			if err != nil {
				continue
			}
			rel, _ := filepath.Rel(root, p)
			s.Items = append(s.Items, &Item{Path: p, Name: prefix + rel, Outline: o})
		}
	}
}

func findSopsFiles(dir string, out *[]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(dir, name)
		if e.IsDir() {
			if !strings.HasPrefix(name, ".") && name != "node_modules" && name != "target" {
				findSopsFiles(p, out)
			}
			continue
		}
		switch filepath.Ext(name) {
		case ".yaml", ".yml", ".json", ".env", ".ini":
		default:
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && info.Size() < 1<<20 {
			*out = append(*out, p)
		}
	}
}

// Lock forgets all decrypted values, loaded keys, cached data keys and the PIN.
func (s *Session) Lock() {
	s.Unlocked, s.Unlocking, s.YubiKeyOnly, s.Browsing = false, false, false, false
	s.gen++
	s.ageKeys, s.yubiKeys = nil, nil
	s.ageRecipients = KeyFileRecipients(s.KeyFiles)
	s.cache.Clear()
	s.clearPins()
	s.PluginMessage = ""
	for _, it := range s.Items {
		it.State, it.Decrypted, it.Err, it.ViaYubiKey = Locked, nil, "", false
		it.History, it.Versions, it.HistoryErr = HistoryNone, nil, ""
	}
	s.prompter.Cancel()
}

func (s *Session) clearPins() {
	s.pinMu.Lock()
	clear(s.pins)
	s.pinMu.Unlock()
}

// Unlock decrypts everything the age key files can open. Items they can't open but that
// are encrypted to a YubiKey are then offered to it (or sent right away, with the setting).
func (s *Session) Unlock() {
	s.Error = ""
	var plain, encrypted []string
	for _, f := range s.KeyFiles {
		if IsEncrypted(f) {
			encrypted = append(encrypted, f)
		} else {
			plain = append(plain, f)
		}
	}
	ids, err := LoadKeyFiles(plain)
	if err != nil {
		s.Error = err.Error()
		return
	}
	if len(encrypted) == 0 {
		s.unlockedWithAgeKeys(ids)
		return
	}
	// Key files encrypted to the YubiKey: one PIN + touch each, on the worker so the UI
	// can show those prompts; then everything decrypts in software.
	yubi, err := YubiKeyIdentities(s.pluginUI())
	if err != nil {
		s.Error = err.Error()
		return
	}
	s.Unlocking = true
	s.PluginMessage = ""
	gen := s.gen
	s.jobs <- func() {
		var err error
		all := ids
		for _, f := range encrypted {
			var more []age.Identity
			if more, err = UnwrapKeyFile(f, yubi); err != nil {
				s.clearPins()
				break
			}
			all = append(all, more...)
		}
		s.post(func() {
			if gen != s.gen {
				return
			}
			s.Unlocking = false
			if err != nil {
				s.Error = err.Error()
			} else {
				s.unlockedWithAgeKeys(all)
			}
			s.changed()
		})
	}
}

func (s *Session) unlockedWithAgeKeys(ids []age.Identity) {
	s.ageKeys = &Keys{Identities: ids}
	if s.ageRecipients == nil {
		s.ageRecipients = map[string]bool{}
	}
	for _, id := range ids {
		if x, ok := id.(*age.X25519Identity); ok {
			s.ageRecipients[x.Recipient().String()] = true
		}
	}
	s.Unlocked, s.Browsing = true, false
	for _, it := range s.Items {
		s.Decrypt(it, false)
	}
}

// UnlockYubiKeyOnly unlocks without age keys: items are decrypted with the YubiKey on
// request (or all at once, with the setting).
func (s *Session) UnlockYubiKeyOnly() {
	s.Error = ""
	if _, err := s.yubikey(); err != nil {
		s.Error = err.Error()
		return
	}
	s.Unlocked, s.YubiKeyOnly = true, true
	if s.YubiKeyDecryptAll {
		s.DecryptPendingWithYubiKey()
	}
}

// Browse opens the vault without keys; every item offers how to decrypt it.
func (s *Session) Browse() {
	s.Error = ""
	s.Unlocked, s.Browsing = true, true
}

// AgeCanOpen reports whether the age key files hold a key the item is encrypted to.
func (s *Session) AgeCanOpen(it *Item) bool {
	for _, r := range it.Outline.Recipients {
		if s.ageRecipients[r] {
			return true
		}
	}
	return false
}

// YubiKeyPending reports items still closed that the YubiKey could open: those the age keys
// couldn't (or, browsing or YubiKey-only, those they can't), if encrypted to a YubiKey.
func (s *Session) YubiKeyPending(it *Item) bool {
	if !it.ToYubiKey() || it.ViaYubiKey {
		return false
	}
	switch it.State {
	case Failed:
		return true
	case Locked:
		return s.YubiKeyOnly || (s.Browsing && !s.AgeCanOpen(it))
	}
	return false
}

// Unreachable: nothing to offer for a closed item (YubiKey-only and not encrypted to one, or
// browsing and neither the age keys nor a YubiKey can open it).
func (s *Session) Unreachable(it *Item) bool {
	return it.State == Locked && !s.YubiKeyPending(it) && (s.YubiKeyOnly || (s.Browsing && !s.AgeCanOpen(it)))
}

func (s *Session) PendingCount() int {
	n := 0
	for _, it := range s.Items {
		if s.YubiKeyPending(it) {
			n++
		}
	}
	return n
}

func (s *Session) DecryptPendingWithYubiKey() {
	for _, it := range s.Items {
		if s.YubiKeyPending(it) {
			s.Decrypt(it, true)
		}
	}
}

// Decrypt decrypts an item with the age keys or with the YubiKey.
func (s *Session) Decrypt(it *Item, withYubiKey bool) {
	if it.State != Locked && it.State != Failed {
		return
	}
	var keys *Keys
	var err error
	if withYubiKey {
		keys, err = s.yubikey()
	} else {
		keys, err = s.ages()
	}
	it.ViaYubiKey = withYubiKey
	if err != nil {
		it.State, it.Err = Failed, err.Error()
		return
	}
	it.State = Loading
	gen, path := s.gen, it.Path
	s.jobs <- func() {
		d, err := DecryptFile(path, *keys, &s.cache)
		if err != nil {
			s.clearPins() // might have been a wrong PIN
		}
		s.post(func() {
			if gen != s.gen {
				return
			}
			if err != nil {
				it.State, it.Err = Failed, err.Error()
			} else {
				it.State, it.Decrypted = Loaded, d
			}
			// The age keys couldn't open it; hand it to the YubiKey if asked to.
			if s.YubiKeyDecryptAll && s.YubiKeyPending(it) {
				s.Decrypt(it, true)
			}
			s.changed()
		})
	}
}

// LoadHistory loads the item's git history with the keys that opened it.
func (s *Session) LoadHistory(it *Item) {
	if it.History == HistoryLoading || it.History == HistoryLoaded {
		return
	}
	keys := s.ageKeys
	if it.ViaYubiKey {
		keys = s.yubiKeys
	}
	if keys == nil {
		it.History, it.HistoryErr = HistoryFailed, "no keys loaded"
		return
	}
	it.History = HistoryLoading
	gen, path := s.gen, it.Path
	s.jobs <- func() {
		versions, err := LoadHistory(path, *keys, &s.cache)
		s.post(func() {
			if gen != s.gen {
				return
			}
			if err != nil {
				it.History, it.HistoryErr = HistoryFailed, err.Error()
			} else {
				it.History, it.Versions = HistoryLoaded, versions
			}
			s.changed()
		})
	}
}

// ages returns the age keys, loading the plain key files on first use (when browsing). Key
// files encrypted to the YubiKey are only opened by a full unlock.
func (s *Session) ages() (*Keys, error) {
	if s.ageKeys != nil {
		return s.ageKeys, nil
	}
	var plain []string
	for _, f := range s.KeyFiles {
		if !IsEncrypted(f) {
			plain = append(plain, f)
		}
	}
	if len(plain) == 0 {
		return nil, errors.New("no age key files set")
	}
	ids, err := LoadKeyFiles(plain)
	if err != nil {
		return nil, err
	}
	s.ageKeys = &Keys{Identities: ids}
	return s.ageKeys, nil
}

// yubikey returns the YubiKey's identities, loaded on first use (it must be plugged in).
func (s *Session) yubikey() (*Keys, error) {
	if s.yubiKeys != nil {
		return s.yubiKeys, nil
	}
	ids, err := YubiKeyIdentities(s.pluginUI())
	if err != nil {
		return nil, err
	}
	s.yubiKeys = &Keys{Identities: ids, YubiKey: true}
	return s.yubiKeys, nil
}

// HasYubiKeyKeys reports whether the YubiKey has been used this session.
func (s *Session) HasYubiKeyKeys() bool { return s.yubiKeys != nil }

// HasAgeKeys reports whether age keys are loaded.
func (s *Session) HasAgeKeys() bool { return s.ageKeys != nil }

var errCancelled = errors.New("cancelled")

// pluginUI routes the YubiKey plugin's messages and prompts to the GUI. The PIN is kept in
// memory until Lock so each file doesn't ask again (the touch is still required).
func (s *Session) pluginUI() *plugin.ClientUI {
	message := func(msg string) {
		s.post(func() {
			s.PluginMessage = msg
			s.changed()
		})
	}
	return &plugin.ClientUI{
		DisplayMessage: func(_, msg string) error {
			message(msg)
			return nil
		},
		RequestValue: func(_, prompt string, secret bool) (string, error) {
			if !secret {
				if v, ok := s.prompter.Text(prompt); ok {
					return v, nil
				}
				return "", errCancelled
			}
			s.pinMu.Lock()
			pin, ok := s.pins[prompt]
			s.pinMu.Unlock()
			if ok {
				return pin, nil
			}
			pin, ok = s.prompter.Secret(prompt)
			if !ok {
				return "", errCancelled
			}
			s.pinMu.Lock()
			s.pins[prompt] = pin
			s.pinMu.Unlock()
			return pin, nil
		},
		Confirm: func(_, prompt, yes, no string) (bool, error) {
			if v, ok := s.prompter.Confirm(prompt, yes, no); ok {
				return v, nil
			}
			return false, errCancelled
		},
		WaitTimer: func(string) { message("Touch your YubiKey…") },
	}
}

// Locations describes the scanned folders: the path when there is one, else a count.
func (s *Session) Locations() string {
	if len(s.Roots) == 1 {
		return Tilde(s.Roots[0])
	}
	return strconv.Itoa(len(s.Roots)) + " folders"
}

// Tilde shortens a path under $HOME to ~/….
func Tilde(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
