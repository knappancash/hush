// The app's state and workflow: which items exist, which keys are loaded, and decrypting with
// age keys or a YubiKey on a background worker. The GUI renders this state and calls its
// methods.
//
// All methods and fields are used from the UI goroutine only. Work runs on one worker
// goroutine (so YubiKey touches happen one at a time) and hands results back through post.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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
	// yubiKeyRetry: the last attempt failed in the YubiKey itself (wrong PIN, cancelled,
	// unplugged), so it's worth trying again.
	yubiKeyRetry bool

	HistoryState HistoryState
	History      *History
	HistoryErr   string

	// rev counts reloads, so results of work started before one are dropped.
	rev int
	// search: searchText for the outline searchOf.
	search   string
	searchOf *Outline
}

// searchText is the item's name and field paths in lower case, one per line, for the search
// (worked out once per outline, not on every frame).
func (it *Item) searchText() string {
	if it.searchOf != it.Outline {
		var b strings.Builder
		b.WriteString(strings.ToLower(it.Name))
		for _, f := range it.Outline.Fields {
			b.WriteByte('\n')
			b.WriteString(strings.ToLower(f.Path))
		}
		it.search, it.searchOf = b.String(), it.Outline
	}
	return it.search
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
// and block until the user answers; ok is false when cancelled. alive reports whether the
// unlock that asked is still current: a prompt for a locked session must not be shown.
type Prompter interface {
	Secret(prompt string, alive func() bool) (value string, ok bool)
	Text(prompt string, alive func() bool) (value string, ok bool)
	Confirm(prompt, yes, no string, alive func() bool) (yesChosen, ok bool)
	// Cancel closes any open prompt (on lock).
	Cancel()
}

// epoch is one unlock's lifetime: the YubiKey identities, unwrapped data keys and PIN it
// gathered. Lock cancels it, so work still queued or running from before can't refill the
// cache, show prompts or use the keys; its context stops git and YubiKey lookups.
type epoch struct {
	cancelled atomic.Bool
	ctx       context.Context
	stop      context.CancelFunc
	cache     KeyCache

	mu      sync.Mutex
	pins    map[string]string
	yubikey []age.Identity
}

func newEpoch() *epoch {
	ctx, stop := context.WithCancel(context.Background())
	return &epoch{ctx: ctx, stop: stop, pins: map[string]string{}}
}

func (e *epoch) alive() bool { return !e.cancelled.Load() }

func (e *epoch) cancel() {
	e.cancelled.Store(true)
	e.stop()
	e.cache.Close()
	e.mu.Lock()
	clear(e.pins)
	e.yubikey = nil
	e.mu.Unlock()
}

// forgetYubiKey drops the PIN and the YubiKey identities after a YubiKey failure, so the next
// attempt asks again and finds a YubiKey plugged in or swapped since.
func (e *epoch) forgetYubiKey() {
	e.mu.Lock()
	clear(e.pins)
	e.yubikey = nil
	e.mu.Unlock()
}

// workQueue is an unbounded FIFO of jobs, so submitting never blocks the UI (a bounded
// channel could deadlock with the worker waiting on the UI to take results).
type workQueue struct {
	mu    sync.Mutex
	cond  *sync.Cond
	items []func()
}

func newWorkQueue() *workQueue {
	q := &workQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *workQueue) push(f func()) {
	q.mu.Lock()
	q.items = append(q.items, f)
	q.mu.Unlock()
	q.cond.Signal()
}

func (q *workQueue) pop() func() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 {
		q.cond.Wait()
	}
	f := q.items[0]
	q.items[0] = nil
	q.items = q.items[1:]
	return f
}

type Session struct {
	Roots    []string
	KeyFiles []string
	// YubiKeyDecryptAll sends every item the YubiKey can open to it right away.
	YubiKeyDecryptAll bool

	Items []*Item
	// Scanning: the folders are being searched for sops files (in the background).
	Scanning bool
	// ScanProblems are folders or sops files the last scan couldn't read.
	ScanProblems []string
	// EncryptedKeyFiles counts key files that are themselves encrypted to a YubiKey.
	EncryptedKeyFiles int

	Unlocked bool
	// Unlocking: waiting for the YubiKey (identities or an encrypted key file).
	Unlocking   bool
	YubiKeyOnly bool
	// Browsing: opened without keys; items are decrypted on request.
	Browsing bool
	// Error for the unlock screen.
	Error string
	// PluginMessage is the YubiKey plugin's latest message (e.g. touch request).
	PluginMessage string

	ageKeys       []age.Identity
	ageRecipients map[string]bool
	// autoBatch: items sent to the YubiKey on their own (the decrypt-all setting) after the
	// age keys couldn't open them; see decrypt.
	autoBatch *atomic.Bool
	ep        *epoch
	scanGen   int

	// yubiKeyIdentities finds the plugged-in YubiKeys (replaced in tests).
	yubiKeyIdentities func(context.Context, *plugin.ClientUI) ([]age.Identity, error)

	jobs, background *workQueue
	post             func(func())
	changed          func()
	prompter         Prompter
}

// NewSession starts the worker. post runs a function on the UI goroutine; changed asks the
// UI to redraw.
func NewSession(post func(func()), changed func(), p Prompter) *Session {
	s := &Session{jobs: newWorkQueue(), background: newWorkQueue(), post: post, changed: changed, prompter: p, ep: newEpoch(), yubiKeyIdentities: YubiKeyIdentities}
	for _, q := range []*workQueue{s.jobs, s.background} {
		go func() {
			for {
				q.pop()()
			}
		}()
	}
	return s
}

// run queues work for the current unlock; it's skipped if the vault is locked before it
// starts, and its result is only applied if the unlock is still current.
func (s *Session) run(work func(ep *epoch) func()) { s.runOn(s.jobs, work) }

// runOn is run on a given queue: jobs, for everything that may use the YubiKey (one prompt
// at a time), or background, for slow work that doesn't (git history), so it doesn't hold up
// decrypting.
func (s *Session) runOn(q *workQueue, work func(ep *epoch) func()) {
	ep := s.ep
	q.push(func() {
		if !ep.alive() {
			return
		}
		apply := work(ep)
		s.post(func() {
			if ep.alive() && ep == s.ep {
				apply()
				s.changed()
			}
		})
	})
}

// Scan locks and searches the folders for sops files in the background, so a large folder
// doesn't freeze the window.
func (s *Session) Scan() {
	s.Lock()
	s.Items, s.ScanProblems, s.Scanning = nil, nil, true
	s.scanGen++
	gen, roots := s.scanGen, append([]string(nil), s.Roots...)
	go func() {
		items, problems := scan(roots)
		s.post(func() {
			if gen != s.scanGen {
				return // a newer scan was started
			}
			s.Items, s.ScanProblems, s.Scanning = items, problems, false
			s.changed()
		})
	}()
}

// scan returns the sops files under roots, and the folders or sops files it couldn't read.
// With several roots, names start with the root's own name to tell them apart; a file
// reachable from two roots is listed once.
func scan(roots []string) ([]*Item, []string) {
	var items []*Item
	var problems []string
	seen, visited := map[string]bool{}, map[string]bool{}
	names := rootNames(roots)
	for i, root := range roots {
		var found []string
		findSopsFiles(root, &found, &problems, visited)
		// Files of a folder first, then its subfolders.
		sort.Slice(found, func(a, b int) bool {
			da, db := filepath.Dir(found[a]), filepath.Dir(found[b])
			if da != db {
				return da < db
			}
			return found[a] < found[b]
		})
		prefix := ""
		if len(roots) > 1 {
			prefix = names[i] + "/"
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
			if errors.Is(err, errNotSops) {
				continue
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", Tilde(p), unwrapPathError(err)))
				continue
			}
			rel, _ := filepath.Rel(root, p)
			items = append(items, &Item{Path: p, Name: prefix + rel, Outline: o})
		}
	}
	return items, problems
}

// rootNames names the scanned folders for item names: their own names, with as many parent
// folders as it takes to tell apart folders of the same name (work/secrets, home/secrets).
func rootNames(roots []string) []string {
	names := make([]string, len(roots))
	for depth := 1; ; depth++ {
		count := map[string]int{}
		for i, r := range roots {
			parts := strings.Split(filepath.Clean(r), string(filepath.Separator))
			names[i] = filepath.Join(parts[max(0, len(parts)-depth):]...)
			count[names[i]]++
		}
		unique := true
		for _, n := range count {
			unique = unique && n == 1
		}
		if unique || depth > 64 {
			return names
		}
	}
}

// findSopsFiles collects the files under dir with a sops extension, following symbolic
// links (visited stops loops of linked folders).
func findSopsFiles(dir string, out, problems *[]string, visited map[string]bool) {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		if visited[real] {
			return
		}
		visited[real] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("%s: %v", Tilde(dir), unwrapPathError(err)))
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(dir, name)
		mode := e.Type()
		if mode&os.ModeSymlink != 0 {
			fi, err := os.Stat(p)
			if err != nil {
				continue // dangling link
			}
			mode = fi.Mode().Type()
		}
		if mode.IsDir() {
			if !strings.HasPrefix(name, ".") && name != "node_modules" && name != "target" {
				findSopsFiles(p, out, problems, visited)
			}
			continue
		}
		switch filepath.Ext(name) {
		case ".yaml", ".yml", ".json", ".env", ".ini":
		default:
			continue
		}
		if mode.IsRegular() {
			*out = append(*out, p)
		}
	}
}

// unwrapPathError drops the path from an *os.PathError (the caller already shows it).
func unwrapPathError(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Lock forgets all decrypted values, loaded keys, cached data keys and the PIN, and cancels
// work and prompts still pending from the unlock.
func (s *Session) Lock() {
	s.Unlocked, s.Unlocking, s.YubiKeyOnly, s.Browsing = false, false, false, false
	s.ep.cancel()
	s.ep = newEpoch()
	s.ageKeys = nil
	s.ageRecipients, s.EncryptedKeyFiles = map[string]bool{}, 0
	s.refreshKeyInfo()
	s.PluginMessage = ""
	for _, it := range s.Items {
		it.State, it.Decrypted, it.Err, it.ViaYubiKey, it.yubiKeyRetry = Locked, nil, "", false, false
		it.HistoryState, it.History, it.HistoryErr = HistoryNone, nil, ""
	}
	s.prompter.Cancel()
}

// refreshKeyInfo finds which recipients the plain key files hold and how many key files are
// encrypted, in the background: key files on a slow mount mustn't freeze the window.
func (s *Session) refreshKeyInfo() {
	ep, files := s.ep, slices.Clone(s.KeyFiles)
	go func() {
		recipients := KeyFileRecipients(files)
		encrypted := 0
		for _, f := range files {
			if IsEncrypted(f) {
				encrypted++
			}
		}
		s.post(func() {
			if ep != s.ep {
				return // locked again since
			}
			for r := range recipients {
				s.ageRecipients[r] = true
			}
			s.EncryptedKeyFiles = encrypted
			s.changed()
		})
	}()
}

// plainKeys loads the keys of the key files that aren't encrypted.
func plainKeys(files []string) ([]age.Identity, error) {
	var plain []string
	for _, f := range files {
		if !IsEncrypted(f) {
			plain = append(plain, f)
		}
	}
	if len(plain) == 0 {
		return nil, errors.New("no age key files set")
	}
	return LoadKeyFiles(plain)
}

// Unlock decrypts everything the age key files can open. Items they can't open but that
// are encrypted to a YubiKey are then offered to it (or sent right away, with the setting).
// Key files are read on the worker; ones encrypted to the YubiKey need its PIN and a touch
// each, and everything then decrypts in software.
func (s *Session) Unlock() {
	s.Error = ""
	s.Unlocking, s.PluginMessage = true, ""
	files := slices.Clone(s.KeyFiles)
	s.run(func(ep *epoch) func() {
		var plain, encrypted []string
		for _, f := range files {
			if IsEncrypted(f) {
				encrypted = append(encrypted, f)
			} else {
				plain = append(plain, f)
			}
		}
		all, err := LoadKeyFiles(plain)
		if err == nil && len(encrypted) > 0 {
			var yubi []age.Identity
			yubi, err = s.loadYubiKey(ep)
			for _, f := range encrypted {
				if err != nil {
					break
				}
				var more []age.Identity
				if more, err = UnwrapKeyFile(f, yubi); err == nil {
					all = append(all, more...)
				}
			}
			if err != nil {
				ep.forgetYubiKey()
			}
		}
		return func() {
			s.Unlocking = false
			if err != nil {
				s.Error = err.Error()
				return
			}
			s.unlockedWithAgeKeys(all)
		}
	})
}

func (s *Session) unlockedWithAgeKeys(ids []age.Identity) {
	s.ageKeys = ids
	if s.ageRecipients == nil {
		s.ageRecipients = map[string]bool{}
	}
	for _, id := range ids {
		if r := recipient(id); r != "" {
			s.ageRecipients[r] = true
		}
	}
	s.Unlocked, s.Browsing = true, false
	s.autoBatch = new(atomic.Bool)
	for _, it := range s.Items {
		s.Decrypt(it, false)
	}
}

// UnlockYubiKeyOnly unlocks without age keys: items are decrypted with the YubiKey on
// request (or all at once, with the setting). Finding the YubiKey happens on the worker.
func (s *Session) UnlockYubiKeyOnly() {
	s.Error = ""
	s.Unlocking, s.PluginMessage = true, ""
	s.run(func(ep *epoch) func() {
		_, err := s.loadYubiKey(ep)
		return func() {
			s.Unlocking = false
			if err != nil {
				s.Error = err.Error()
				return
			}
			s.Unlocked, s.YubiKeyOnly = true, true
			if s.YubiKeyDecryptAll {
				s.DecryptPendingWithYubiKey()
			}
		}
	})
}

// Browse opens the vault without keys; every item offers how to decrypt it.
func (s *Session) Browse() {
	s.Error = ""
	s.Unlocked, s.Browsing = true, true
}

// AgeCanOpen reports whether the age key files hold keys for enough of the item's key groups.
// Unlocked with the YubiKey only, the age key files aren't used.
func (s *Session) AgeCanOpen(it *Item) bool {
	return !s.YubiKeyOnly && it.Outline.Opens(func(r string) bool { return s.ageRecipients[r] })
}

// yubiKeyCanOpen reports whether the item is encrypted to a YubiKey, and a YubiKey together
// with the age keys (unless YubiKey-only) covers enough of its key groups.
func (s *Session) yubiKeyCanOpen(it *Item) bool {
	toYubiKey := slices.ContainsFunc(it.Outline.Groups, func(g []string) bool { return slices.ContainsFunc(g, IsYubiKeyRecipient) })
	return toYubiKey && it.Outline.Opens(func(r string) bool {
		return IsYubiKeyRecipient(r) || (!s.YubiKeyOnly && s.ageRecipients[r])
	})
}

// YubiKeyPending reports items still closed that the YubiKey could open: those the age keys
// couldn't (or, browsing or YubiKey-only, those they can't), if encrypted to a YubiKey.
func (s *Session) YubiKeyPending(it *Item) bool {
	if !s.yubiKeyCanOpen(it) || it.ViaYubiKey {
		return false
	}
	switch it.State {
	case Failed:
		// Only when the age keys didn't match or the YubiKey failed; not for a broken file.
		return it.Err == ErrNoKey.Error() || it.yubiKeyRetry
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

// DecryptPendingWithYubiKey sends every pending item to the YubiKey. If the PIN prompt is
// cancelled or the YubiKey fails, the rest stay pending instead of asking again for each.
func (s *Session) DecryptPendingWithYubiKey() {
	batch := new(atomic.Bool)
	for _, it := range s.Items {
		if s.YubiKeyPending(it) {
			s.decrypt(it, true, batch)
		}
	}
}

// Decrypt decrypts an item with the age keys, or with the YubiKey (plus the age keys, for
// files whose key groups need both, unless unlocked with the YubiKey only).
func (s *Session) Decrypt(it *Item, withYubiKey bool) { s.decrypt(it, withYubiKey, nil) }

// decrypt is Decrypt as part of a batch of YubiKey decryptions (or nil), which stops at the
// first real YubiKey failure.
func (s *Session) decrypt(it *Item, withYubiKey bool, batch *atomic.Bool) {
	// While unlocking, the keys being loaded will decrypt it; asked now, it would miss them.
	if (it.State != Locked && it.State != Failed) || s.Unlocking {
		return
	}
	prevState, prevErr, rev := it.State, it.Err, it.rev
	it.State, it.ViaYubiKey = Loading, withYubiKey
	path, ageKeys, files := it.Path, s.ageKeys, slices.Clone(s.KeyFiles)
	if s.YubiKeyOnly {
		files = nil
	}
	s.run(func(ep *epoch) func() {
		if batch != nil && batch.Load() {
			return func() { // left for later
				if it.rev == rev {
					it.State, it.Err, it.ViaYubiKey = prevState, prevErr, false
				}
			}
		}
		// Browsing, the plain key files are loaded on first use.
		loaded := ageKeys == nil && files != nil
		var err error
		if loaded {
			ageKeys, err = plainKeys(files)
			if err != nil && withYubiKey {
				err = nil // the YubiKey may open it on its own
			}
		}
		keys := Keys{Age: ageKeys}
		var d *Decrypted
		// yubiKeyFailed: the YubiKey itself failed (not found, wrong PIN, cancelled prompt),
		// as opposed to not being a recipient or the file being broken. Then the PIN and
		// the YubiKey are looked up again next time, the batch stops, and the item stays
		// offered to the YubiKey.
		var yubiKeyFailed bool
		if err == nil && withYubiKey {
			keys.YubiKey, err = s.loadYubiKey(ep)
			yubiKeyFailed = err != nil
		}
		if err == nil {
			d, err = DecryptFile(path, keys, &ep.cache)
			var ke *keyError
			yubiKeyFailed = errors.As(err, &ke) && ke.yubiKey
		}
		if yubiKeyFailed {
			ep.forgetYubiKey()
			if batch != nil {
				batch.Store(true)
			}
		}
		return func() {
			if loaded && s.ageKeys == nil && ageKeys != nil {
				s.ageKeys = ageKeys
			}
			if it.rev != rev {
				return // reloaded meanwhile; this was the old content
			}
			it.yubiKeyRetry = yubiKeyFailed
			if err != nil {
				it.State, it.Err = Failed, err.Error()
				it.ViaYubiKey = withYubiKey && !yubiKeyFailed
			} else {
				it.State, it.Decrypted = Loaded, d
			}
			// The age keys couldn't open it; hand it to the YubiKey if asked to.
			if !withYubiKey && s.YubiKeyDecryptAll && s.YubiKeyPending(it) {
				s.decrypt(it, true, s.autoBatch)
			}
		}
	})
}

// Reload reads the item's file again, e.g. after editing it with sops, and decrypts it again
// if the age keys can. One the YubiKey opened is offered to it again instead of asking for a
// touch unprompted. done gets an error if the file can no longer be read.
func (s *Session) Reload(it *Item, done func(error)) {
	if it.State == Loading {
		done(errors.New("still decrypting, try again in a moment"))
		return
	}
	path := it.Path
	s.run(func(ep *epoch) func() {
		o, err := ReadOutline(path)
		return func() {
			it.rev++
			it.HistoryState, it.History, it.HistoryErr = HistoryNone, nil, ""
			if err != nil {
				// Don't leave the old values up as if they were current.
				it.State, it.Decrypted, it.Err, it.ViaYubiKey, it.yubiKeyRetry = Failed, nil, err.Error(), false, false
				done(err)
				return
			}
			it.Outline = o
			it.State, it.Decrypted, it.Err, it.ViaYubiKey, it.yubiKeyRetry = Locked, nil, "", false, false
			// As after unlocking: decrypted if the age keys can, otherwise failed (and so
			// offered to the YubiKey, if it can open it).
			if s.Unlocked && !s.Browsing && !s.YubiKeyOnly {
				if s.AgeCanOpen(it) {
					s.Decrypt(it, false)
				} else {
					it.State, it.Err = Failed, ErrNoKey.Error()
				}
			}
			done(nil)
		}
	})
}

// LoadHistory loads the item's git history with the age keys and, if withYubiKey, the
// YubiKey (when it was used already). Loaded on its own for an item the age keys opened, it
// doesn't use the YubiKey, so selecting an item never asks for a touch. After a failure it
// only runs again when asked to (Retry), not on every frame.
func (s *Session) LoadHistory(it *Item, withYubiKey bool) {
	if it.HistoryState == HistoryLoading || it.HistoryState == HistoryLoaded || it.State != Loaded {
		return
	}
	it.HistoryState = HistoryLoading
	path, current, ageKeys, rev := it.Path, it.Decrypted.Fields, s.ageKeys, it.rev
	q := s.background
	if withYubiKey {
		q = s.jobs
	}
	s.runOn(q, func(ep *epoch) func() {
		keys := Keys{Age: ageKeys}
		var err error
		if withYubiKey {
			// Found again if a failure made the unlock forget it.
			keys.YubiKey, err = s.loadYubiKey(ep)
		}
		var versions []*Version
		if err == nil {
			versions, err = LoadHistory(ep.ctx, path, keys, &ep.cache)
		}
		var ke *keyError
		if withYubiKey && err != nil && (errors.As(err, &ke) && ke.yubiKey || keys.YubiKey == nil) {
			ep.forgetYubiKey() // might have been a wrong PIN; ask again next time
		}
		var h *History
		if err == nil {
			h = summarize(versions, current)
		}
		return func() {
			if it.rev != rev {
				return // reloaded since; this history belongs to the old content
			}
			if err != nil {
				it.HistoryState, it.HistoryErr = HistoryFailed, err.Error()
			} else {
				it.HistoryState, it.History = HistoryLoaded, h
			}
		}
	})
}

func (s *Session) loadYubiKey(ep *epoch) ([]age.Identity, error) {
	ep.mu.Lock()
	ids := ep.yubikey
	ep.mu.Unlock()
	if ids != nil {
		return ids, nil
	}
	ids, err := s.yubiKeyIdentities(ep.ctx, s.pluginUI(ep))
	if err != nil {
		return nil, err
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	if !ep.alive() {
		return nil, errCancelled
	}
	ep.yubikey = ids
	return ids, nil
}

// HasYubiKeyKeys reports whether the YubiKey has been used in this unlock.
func (s *Session) HasYubiKeyKeys() bool {
	s.ep.mu.Lock()
	defer s.ep.mu.Unlock()
	return s.ep.yubikey != nil
}

var errCancelled = errors.New("cancelled")

// pluginUI routes the YubiKey plugin's messages and prompts to the GUI, for one unlock. The
// PIN is kept until Lock so each file doesn't ask again (the touch is still required).
func (s *Session) pluginUI(ep *epoch) *plugin.ClientUI {
	message := func(msg string) {
		s.post(func() {
			if ep == s.ep {
				s.PluginMessage = msg
				s.changed()
			}
		})
	}
	return &plugin.ClientUI{
		DisplayMessage: func(_, msg string) error {
			message(msg)
			return nil
		},
		RequestValue: func(_, prompt string, secret bool) (string, error) {
			if !ep.alive() {
				return "", errCancelled
			}
			if !secret {
				if v, ok := s.prompter.Text(prompt, ep.alive); ok {
					return v, nil
				}
				return "", errCancelled
			}
			ep.mu.Lock()
			pin, ok := ep.pins[prompt]
			ep.mu.Unlock()
			if ok {
				return pin, nil
			}
			pin, ok = s.prompter.Secret(prompt, ep.alive)
			if !ok {
				return "", errCancelled
			}
			// Checked under the lock that cancel also takes, so a PIN can't be stored after
			// Lock cleared them.
			ep.mu.Lock()
			defer ep.mu.Unlock()
			if !ep.alive() {
				return "", errCancelled
			}
			ep.pins[prompt] = pin
			return pin, nil
		},
		Confirm: func(_, prompt, yes, no string) (bool, error) {
			if !ep.alive() {
				return false, errCancelled
			}
			if v, ok := s.prompter.Confirm(prompt, yes, no, ep.alive); ok {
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
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return p
}
