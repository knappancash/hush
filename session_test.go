package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

type nopPrompter struct{}

func (nopPrompter) Secret(string, func() bool) (string, bool)                { return "", false }
func (nopPrompter) Text(string, func() bool) (string, bool)                  { return "", false }
func (nopPrompter) Confirm(string, string, string, func() bool) (bool, bool) { return false, false }
func (nopPrompter) Cancel()                                                  {}

const (
	ageRecipient     = "age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq"
	yubikeyRecipient = "age1yubikey1qwk0hmvx977fpwa3a7rgu657zyqrg7dlutpr6azaptm3l9qtq036z5lhd2s"
)

// Which items are offered to the YubiKey, to the age keys, or to nothing, in each mode.
func TestDecryptOffers(t *testing.T) {
	item := func(state State, recipients ...string) *Item {
		return &Item{State: state, Outline: &Outline{Groups: [][]string{recipients}, Threshold: 1}}
	}
	s := NewSession(func(f func()) { f() }, func() {}, nopPrompter{})
	s.ageRecipients = map[string]bool{ageRecipient: true}

	ageOnly := item(Locked, ageRecipient)
	both := item(Locked, ageRecipient, yubikeyRecipient)
	yubiOnly := item(Locked, yubikeyRecipient)
	neither := item(Locked, "age1someoneelse")

	// Browsing: the age keys take what they can open; the YubiKey the rest it can open.
	s.Browsing = true
	for _, c := range []struct {
		it                        *Item
		age, yubikey, unreachable bool
	}{
		{ageOnly, true, false, false},
		{both, true, false, false},
		{yubiOnly, false, true, false},
		{neither, false, false, true},
	} {
		if got := [3]bool{s.AgeCanOpen(c.it), s.YubiKeyPending(c.it), s.Unreachable(c.it)}; got != [3]bool{c.age, c.yubikey, c.unreachable} {
			t.Errorf("browsing %v: age/yubikey/unreachable = %v", c.it.Outline.Groups, got)
		}
	}
	// Two key groups both needed: an age key alone isn't enough, so the YubiKey (with the age
	// keys) is offered right away; without a key for the age group, nothing can open it.
	mixed := &Item{State: Locked, Outline: &Outline{Groups: [][]string{{ageRecipient}, {yubikeyRecipient}}, Threshold: 2}}
	if s.AgeCanOpen(mixed) || !s.YubiKeyPending(mixed) {
		t.Error("mixed key groups: YubiKey not offered")
	}
	foreign := &Item{State: Locked, Outline: &Outline{Groups: [][]string{{"age1someoneelse"}, {yubikeyRecipient}}, Threshold: 2}}
	if s.YubiKeyPending(foreign) || !s.Unreachable(foreign) {
		t.Error("mixed key groups without the age key: offered anyway")
	}

	// After an age-key unlock, only failed items go to the YubiKey (once).
	s.Browsing = false
	failed := item(Failed, yubikeyRecipient)
	failed.Err = ErrNoKey.Error()
	if !s.YubiKeyPending(failed) || s.YubiKeyPending(yubiOnly) {
		t.Error("after unlock only failed YubiKey items should be pending")
	}
	failed.ViaYubiKey = true
	if s.YubiKeyPending(failed) {
		t.Error("an item the YubiKey already failed on is offered again")
	}
	// A broken file (here: changed outside sops) isn't handed to the YubiKey; its error shows.
	tampered := item(Failed, ageRecipient, yubikeyRecipient)
	tampered.Err = errIntegrity.Error()
	if s.YubiKeyPending(tampered) {
		t.Error("a file that failed its integrity check is offered to the YubiKey")
	}
	if s.YubiKeyPending(item(Failed, "age1someoneelse")) {
		t.Error("an item not encrypted to a YubiKey is offered to it")
	}

	// YubiKey only: every YubiKey item is pending; others can't be opened.
	s.YubiKeyOnly = true
	if !s.YubiKeyPending(yubiOnly) || !s.Unreachable(ageOnly) {
		t.Error("YubiKey-only mode offers")
	}
}

// Scanning finds sops files (not other YAML), skips hidden and vendor folders, prefixes
// names with the folder when there are several, and lists a file reachable twice once.
func TestScan(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for _, d := range []string{filepath.Join(a, "sub"), filepath.Join(a, ".git"), filepath.Join(a, "node_modules"), b} {
		os.MkdirAll(d, 0o700)
	}
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("k: v\n"), 0o600)
	enc := run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml")
	for _, p := range []string{"a/top.yaml", "a/sub/nested.yaml", "a/.git/hidden.yaml", "a/node_modules/vendor.yaml", "b/other.yaml"} {
		os.WriteFile(filepath.Join(dir, p), enc, 0o600)
	}
	os.WriteFile(filepath.Join(a, "not-sops.yaml"), []byte("sops: maybe\n"), 0o600)

	var names []string
	items, _ := scan([]string{a, b, filepath.Join(a, "sub")})
	for _, it := range items {
		names = append(names, it.Name)
	}
	want := []string{"a/top.yaml", "a/sub/nested.yaml", "b/other.yaml"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("scan = %v, want %v", names, want)
	}
	if got, _ := scan([]string{a}); len(got) != 2 || got[0].Name != "top.yaml" || got[0].Title() != "top" || got[1].Folder() != "sub" {
		t.Fatalf("single folder: %+v", got)
	}
}

func TestTilde(t *testing.T) {
	home, _ := os.UserHomeDir()
	for in, want := range map[string]string{
		home:                     "~",
		filepath.Join(home, "x"): "~/x",
		home + "2/x":             home + "2/x",
		"/elsewhere":             "/elsewhere",
	} {
		if got := Tilde(in); got != want {
			t.Errorf("Tilde(%q) = %q, want %q", in, got, want)
		}
	}
}

// Folders given on the command line are saved as absolute paths.
func TestCommandLineFoldersAreAbsolute(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	h := &harness{t: t}
	h.u = newUI(func() {}, []string{"."})
	h.waitScanned()
	if got := loadConfig().Roots; len(got) != 1 || !filepath.IsAbs(got[0]) {
		t.Fatalf("saved roots %v", got)
	}
}

// recordingPrompter counts prompts that reach the user.
type recordingPrompter struct{ asked int }

func (p *recordingPrompter) Secret(string, func() bool) (string, bool) {
	p.asked++
	return "1234", true
}
func (p *recordingPrompter) Text(string, func() bool) (string, bool) { p.asked++; return "", false }
func (p *recordingPrompter) Confirm(string, string, string, func() bool) (bool, bool) {
	p.asked++
	return false, false
}
func (p *recordingPrompter) Cancel() {}

// uiQueue stands in for the UI goroutine: posted functions run when the test drains it.
type uiQueue struct {
	mu sync.Mutex
	fs []func()
}

func (q *uiQueue) post(f func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.fs = append(q.fs, f)
}

func (q *uiQueue) drain() {
	q.mu.Lock()
	fs := q.fs
	q.fs = nil
	q.mu.Unlock()
	for _, f := range fs {
		f()
	}
}

// After Lock, the old unlock's plugin UI asks nothing, caches no PIN and its data-key cache
// refuses new keys, so work still running from before the lock leaves nothing behind.
func TestLockCancelsPendingWork(t *testing.T) {
	p := &recordingPrompter{}
	q := &uiQueue{}
	s := NewSession(q.post, func() {}, p)
	old := s.ep
	ui := s.pluginUI(old)
	if pin, err := ui.RequestValue("yubikey", "PIN", true); err != nil || pin != "1234" || p.asked != 1 {
		t.Fatalf("before lock: %q %v asked=%d", pin, err, p.asked)
	}
	s.Lock()
	if _, err := ui.RequestValue("yubikey", "PIN", true); !errors.Is(err, errCancelled) || p.asked != 1 {
		t.Fatalf("after lock the old unlock still prompted or answered: %v asked=%d", err, p.asked)
	}
	if len(old.pins) != 0 {
		t.Fatal("PIN kept after lock")
	}
	old.cache.put("enc", []byte("data key"))
	if _, ok := old.cache.get("enc"); ok {
		t.Fatal("a locked unlock's cache accepted a data key")
	}
	ran := false
	s.run(func(*epoch) func() { return func() { ran = true } })
	s.Lock() // before the worker gets to it
	time.Sleep(50 * time.Millisecond)
	q.drain()
	if ran {
		t.Fatal("work from a locked unlock was applied")
	}
}

// Submitting lots of work never blocks the UI, even while results aren't being taken.
func TestQueuesDontBlock(t *testing.T) {
	q := newWorkQueue()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100000; i++ {
			q.push(func() {})
		}
		u := &UI{invalidate: func() {}}
		for i := 0; i < 100000; i++ {
			u.post(func() {})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("queueing blocked")
	}
}

// Unreadable folders, broken sops files and oversized files are reported, not dropped.
func TestScanProblems(t *testing.T) {
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	os.MkdirAll(locked, 0o700)
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("sops:\n  mac: [\n  lastmodified: x\n"), 0o600)
	// sops writes its metadata at the end.
	os.WriteFile(filepath.Join(dir, "big.yaml"), append(bytes.Repeat([]byte("# filler\n"), maxFileSize/9+1), "sops: {mac: x, lastmodified: y}\n"...), 0o600)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("just: yaml\n"), 0o600)
	// Not sops files: a big one, and one that merely contains the words sops looks for.
	os.WriteFile(filepath.Join(dir, "package-lock.json"), append([]byte(`{"x": "`), append(bytes.Repeat([]byte("a"), maxFileSize), `"}`...)...), 0o600)
	os.WriteFile(filepath.Join(dir, "lookalike.yaml"), []byte("machine: x\nlastmodified: y\nsops_note: z\n"), 0o600)

	items, problems := scan([]string{dir})
	if len(items) != 0 {
		t.Fatalf("items %v", items)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{"locked: permission denied", "broken.yaml", "big.yaml: larger than 1 MB"} {
		if os.Getuid() == 0 && strings.Contains(want, "permission") {
			continue
		}
		if !strings.Contains(joined, want) {
			t.Errorf("problems %q lack %q", joined, want)
		}
	}
	for _, name := range []string{"plain.yaml", "package-lock.json", "lookalike.yaml"} {
		if strings.Contains(joined, name) {
			t.Errorf("%s, not a sops file, was reported as a problem", name)
		}
	}
}

// testSession is a session whose results are applied when settle is called (standing in for
// the UI goroutine), with one sops file encrypted to the age key in keyFile.
func testSession(t *testing.T) (s *Session, settle func(), path, keyFile string) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: b\n"), 0o600)
	path = filepath.Join(dir, "s.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	q := &uiQueue{}
	s = NewSession(q.post, func() {}, nopPrompter{})
	s.KeyFiles = []string{keyFile}
	settle = func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			q.drain()
			busy := s.Unlocking
			for _, it := range s.Items {
				busy = busy || it.State == Loading
			}
			if !busy {
				q.drain()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timed out")
	}
	return s, settle, path, keyFile
}

// Unlocked with the YubiKey only, the age key files aren't used, even for a file they open.
func TestYubiKeyOnlyIgnoresAgeKeys(t *testing.T) {
	s, settle, path, _ := testSession(t)
	other, _ := age.GenerateX25519Identity()
	s.yubiKeyIdentities = func(context.Context, *plugin.ClientUI) ([]age.Identity, error) {
		return []age.Identity{other}, nil
	}
	o, _ := ReadOutline(path)
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	s.Lock()
	settle()
	s.UnlockYubiKeyOnly()
	settle()
	if !s.YubiKeyOnly || s.AgeCanOpen(it) {
		t.Fatal("age keys count in YubiKey-only mode")
	}
	s.Decrypt(it, true)
	settle()
	if it.State != Failed || it.Err != ErrNoKey.Error() {
		t.Fatalf("YubiKey-only decrypt: state %v err %q", it.State, it.Err)
	}
}

// Sending several items to the YubiKey stops at the first real failure (here a cancelled
// lookup) instead of asking again for each; all stay offered to the YubiKey.
func TestYubiKeyBatchStopsOnFailure(t *testing.T) {
	s, settle, path, _ := testSession(t)
	calls := 0
	s.yubiKeyIdentities = func(context.Context, *plugin.ClientUI) ([]age.Identity, error) {
		calls++
		return nil, errCancelled
	}
	for range 3 {
		s.Items = append(s.Items, &Item{Path: path, Outline: &Outline{Groups: [][]string{{yubikeyRecipient}}, Threshold: 1}})
	}
	s.Unlocked, s.YubiKeyOnly = true, true
	s.DecryptPendingWithYubiKey()
	settle()
	if calls != 1 {
		t.Fatalf("YubiKey asked %d times", calls)
	}
	if s.PendingCount() != 3 {
		t.Fatalf("%d of 3 items still offered to the YubiKey", s.PendingCount())
	}
}

// Reloading an item the age keys can't open (anymore) leaves it failed, as after unlocking,
// so it's offered to the YubiKey again if that can open it.
func TestReloadKeepsUnlockState(t *testing.T) {
	s, settle, path, keyFile := testSession(t)
	o, _ := ReadOutline(path)
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	s.Unlock()
	settle()
	if it.State != Loaded {
		t.Fatalf("unlock: %v %s", it.State, it.Err)
	}
	stranger, _ := age.GenerateX25519Identity()
	// Re-encrypted to someone else only.
	os.WriteFile(path, run(t, filepath.Dir(path), keyFile, "sops", "encrypt", "--age", stranger.Recipient().String(), "--filename-override", "s.yaml", "plain.yaml"), 0o600)
	reloaded := false
	s.Reload(it, func(err error) {
		if err != nil {
			t.Error(err)
		}
		reloaded = true
	})
	// History asked for before the reload is applied belongs to the old content.
	s.LoadHistory(it, false)
	for !reloaded {
		settle()
	}
	settle()
	time.Sleep(50 * time.Millisecond)
	settle()
	if it.State != Failed || it.Err != ErrNoKey.Error() {
		t.Fatalf("after reload: state %v err %q", it.State, it.Err)
	}
	if it.HistoryState != HistoryNone {
		t.Fatalf("history of the old content applied after reload: %v", it.HistoryState)
	}
	// A file that can't be read anymore doesn't leave the old values up.
	it.State, it.Decrypted = Loaded, &Decrypted{}
	os.Remove(path)
	failed := false
	s.Reload(it, func(err error) { failed = err != nil })
	for deadline := time.Now().Add(5 * time.Second); !failed && time.Now().Before(deadline); {
		settle()
	}
	if !failed || it.State != Failed || it.Decrypted != nil {
		t.Fatalf("failed reload: state %v", it.State)
	}
}

// The watcher reloads a changed file in place, adds a new one and drops a removed one,
// without locking.
func TestWatch(t *testing.T) {
	s, settle, path, keyFile := testSession(t)
	dir := filepath.Dir(path)
	q := &uiQueue{}
	s.post = q.post
	waitFor := func(what string, cond func() bool) {
		for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for " + what)
			}
			q.drain()
		}
	}
	value := func(it *Item) string {
		if it.State != Loaded || len(it.Decrypted.Fields) == 0 {
			return ""
		}
		return it.Decrypted.Fields[0].Value
	}
	s.Roots = []string{dir}
	s.Scan()
	waitFor("scan", func() bool { return !s.Scanning })
	s.Unlock()
	waitFor("unlock", func() bool { return len(s.Items) == 1 && value(s.Items[0]) == "b" })
	it := s.Items[0]
	var reloaded atomic.Int32
	s.Watch(20*time.Millisecond, func(*Item) { reloaded.Add(1) })

	recipient := it.Outline.Groups[0][0]
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: c\n"), 0o600)
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--age", recipient, "plain.yaml"), 0o600)
	waitFor("reload", func() bool { return value(it) == "c" })
	if !s.Unlocked || len(s.Items) != 1 || s.Items[0] != it || reloaded.Load() == 0 {
		t.Fatalf("changed file: unlocked %v, %d items, reloaded %d", s.Unlocked, len(s.Items), reloaded.Load())
	}

	added := filepath.Join(dir, "t.yaml")
	data, _ := os.ReadFile(path)
	os.WriteFile(added, data, 0o600)
	waitFor("added file", func() bool { return len(s.Items) == 2 && value(s.Items[1]) == "c" })
	os.Remove(added)
	waitFor("removed file", func() bool { return len(s.Items) == 1 && s.Items[0] == it })
	settle()
}

// fakeYubiKey puts the fake age-plugin-yubikey (testdata/fakeyubikey, PIN 123456) on PATH
// and returns its recipient.
func fakeYubiKey(t *testing.T) string {
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "age-plugin-yubikey"), "./testdata/fakeyubikey")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the fake plugin: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	key, _ := age.GenerateX25519Identity()
	recipient := plugin.EncodeRecipient("yubikey", []byte(key.Recipient().String()))
	t.Setenv("FAKE_YUBIKEY_IDENTITY", plugin.EncodeIdentity("yubikey", []byte(key.String())))
	if !IsYubiKeyRecipient(recipient) {
		t.Fatalf("not a YubiKey recipient: %s", recipient)
	}
	return recipient
}

// A key file encrypted to the YubiKey is opened with one PIN at unlock, and its keys then
// decrypt the files.
func TestUnlockWithEncryptedKeyFile(t *testing.T) {
	need(t, "sops")
	s, settle, path, keyFile := testSession(t)
	recipient := fakeYubiKey(t)
	plain, _ := os.ReadFile(keyFile)
	r, err := plugin.NewRecipient(recipient, &plugin.ClientUI{})
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, r)
	w.Write(plain)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(keyFile, enc.Bytes(), 0o600)
	p := &pinPrompter{pin: "123456"}
	s.prompter = p
	o, _ := ReadOutline(path)
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	s.Lock()
	for deadline := time.Now().Add(5 * time.Second); s.EncryptedKeyFiles == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		settle() // the key files are looked at in the background
	}
	if s.EncryptedKeyFiles != 1 || s.AgeCanOpen(it) {
		t.Fatalf("encrypted key files %d", s.EncryptedKeyFiles)
	}
	s.Unlock()
	settle()
	if s.Error != "" || it.State != Loaded || p.asked.Load() != 1 {
		t.Fatalf("unlock: %q, item %v %s, PIN asked %d times", s.Error, it.State, it.Err, p.asked.Load())
	}
}

// pinPrompter answers PIN prompts with pin, counting them.
type pinPrompter struct {
	nopPrompter
	pin   string
	asked atomic.Int32
}

func (p *pinPrompter) Secret(string, func() bool) (string, bool) {
	p.asked.Add(1)
	return p.pin, true
}

// The YubiKey path end to end, through the real age plugin client and a fake
// age-plugin-yubikey (testdata/fakeyubikey) that asks for a PIN: the right PIN decrypts and
// is asked once for several files; a wrong one fails, is forgotten and keeps the item offered.
func TestYubiKeyPlugin(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	recipient := fakeYubiKey(t)
	var items []*Item
	for _, name := range []string{"a.yaml", "b.yaml"} {
		os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("token: "+name+"\n"), 0o600)
		path := filepath.Join(dir, name)
		os.WriteFile(path, run(t, dir, "", "sops", "encrypt", "--age", recipient, "plain.yaml"), 0o600)
		o, err := ReadOutline(path)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, &Item{Path: path, Outline: o})
	}

	for _, c := range []struct {
		pin string
		ok  bool
	}{{"123456", true}, {"000000", false}} {
		p := &pinPrompter{pin: c.pin}
		q := &uiQueue{}
		s := NewSession(q.post, func() {}, p)
		for _, it := range items {
			it.State, it.Decrypted, it.Err, it.ViaYubiKey = Locked, nil, "", false
		}
		s.Items = items
		s.UnlockYubiKeyOnly()
		for deadline := time.Now().Add(20 * time.Second); s.Unlocking || slices.ContainsFunc(items, func(it *Item) bool { return it.State == Loading }); {
			if time.Now().After(deadline) {
				t.Fatal("timed out")
			}
			time.Sleep(10 * time.Millisecond)
			q.drain()
			if s.Unlocked && items[0].State == Locked {
				s.DecryptPendingWithYubiKey()
			}
		}
		if s.Error != "" {
			t.Fatalf("pin %s: %s", c.pin, s.Error)
		}
		if c.ok {
			for _, it := range items {
				if it.State != Loaded || !strings.Contains(it.Decrypted.Fields[0].Value, ".yaml") {
					t.Fatalf("right PIN: %v %s", it.State, it.Err)
				}
			}
			if p.asked.Load() != 1 {
				t.Fatalf("PIN asked %d times for two files", p.asked.Load())
			}
		} else {
			if items[0].State != Failed || !s.YubiKeyPending(items[0]) || p.asked.Load() != 1 {
				t.Fatalf("wrong PIN: state %v pending %v asked %d", items[0].State, s.YubiKeyPending(items[0]), p.asked.Load())
			}
			if len(s.ep.pins) != 0 {
				t.Fatal("wrong PIN kept")
			}
		}
	}
}

// A file that fails to decrypt for its own reasons (here: changed outside sops) isn't
// treated as a YubiKey failure: its error stays, and it isn't offered to the YubiKey again.
func TestBrokenFileNotAYubiKeyFailure(t *testing.T) {
	s, settle, path, _ := testSession(t)
	data, _ := os.ReadFile(path)
	os.WriteFile(path, bytes.Replace(data, []byte("mac: ENC[AES256_GCM,data:"), []byte("mac: ENC[AES256_GCM,data:AAAA"), 1), 0o600)
	o, _ := ReadOutline(path)
	o.Groups = append(o.Groups, []string{yubikeyRecipient})
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	s.yubiKeyIdentities = func(context.Context, *plugin.ClientUI) ([]age.Identity, error) {
		other, _ := age.GenerateX25519Identity()
		return []age.Identity{other}, nil
	}
	s.Browse()
	s.Decrypt(it, true)
	settle()
	if it.State != Failed || it.Err != errIntegrity.Error() || s.YubiKeyPending(it) {
		t.Fatalf("state %v err %q pending %v", it.State, it.Err, s.YubiKeyPending(it))
	}
}

// Scanning follows links to sops files and folders (without looping on a link cycle), and
// names folders of the same name by their parents.
func TestScanFollowsLinks(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	real := filepath.Join(dir, "real")
	os.MkdirAll(filepath.Join(real, "nested"), 0o700)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: b\n"), 0o600)
	enc := run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml")
	os.WriteFile(filepath.Join(real, "nested", "s.yaml"), enc, 0o600)
	os.WriteFile(filepath.Join(real, "t.yaml"), enc, 0o600)
	root := filepath.Join(dir, "work", "secrets")
	os.MkdirAll(root, 0o700)
	os.Symlink(filepath.Join(real, "t.yaml"), filepath.Join(root, "linked.yaml"))
	os.Symlink(filepath.Join(real, "nested"), filepath.Join(root, "linkdir"))
	os.Symlink(root, filepath.Join(root, "linkdir", "loop")) // a cycle
	other := filepath.Join(dir, "home", "secrets")
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, "u.yaml"), enc, 0o600)

	items, problems := scan([]string{root, other})
	var names []string
	for _, it := range items {
		names = append(names, it.Name)
	}
	want := []string{"work/secrets/linked.yaml", "work/secrets/linkdir/s.yaml", "home/secrets/u.yaml"}
	if !reflect.DeepEqual(names, want) || len(problems) != 0 {
		t.Fatalf("names %q, problems %q", names, problems)
	}
}

// A decryption asked for while a reload is pending doesn't overwrite the reloaded content
// with the old one.
func TestReloadOverlappingDecrypt(t *testing.T) {
	s, settle, path, keyFile := testSession(t)
	o, _ := ReadOutline(path)
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	s.Browse()
	// The file changes: reload is queued first, then a decrypt (of the old outline).
	run(t, filepath.Dir(path), keyFile, "sops", "set", path, `["a"]`, `"new"`)
	reloaded := false
	s.Reload(it, func(error) { reloaded = true })
	s.Decrypt(it, false)
	for deadline := time.Now().Add(5 * time.Second); !reloaded && time.Now().Before(deadline); {
		settle()
	}
	settle()
	if it.State == Loaded {
		t.Fatalf("the decrypt from before the reload was applied: %+v", it.Decrypted.Fields)
	}
	s.Decrypt(it, false)
	settle()
	if it.State != Loaded || it.Decrypted.Fields[0].Value != "new" {
		t.Fatalf("after reload: %v %s", it.State, it.Err)
	}
}

// Loading history with the YubiKey finds it again if a failure made the unlock forget it.
func TestHistoryFindsYubiKeyAgain(t *testing.T) {
	s, settle, path, _ := testSession(t)
	calls := 0
	s.yubiKeyIdentities = func(context.Context, *plugin.ClientUI) ([]age.Identity, error) {
		calls++
		other, _ := age.GenerateX25519Identity()
		return []age.Identity{other}, nil
	}
	o, _ := ReadOutline(path)
	it := &Item{Path: path, Outline: o, State: Loaded, Decrypted: &Decrypted{}, ViaYubiKey: true}
	s.Items = []*Item{it}
	s.Browse()
	s.ep.forgetYubiKey()
	s.LoadHistory(it, true)
	for deadline := time.Now().Add(5 * time.Second); it.HistoryState == HistoryLoading && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		settle()
	}
	if calls != 1 || it.HistoryErr != errNoRepo.Error() {
		t.Fatalf("YubiKey looked up %d times, history %v %q", calls, it.HistoryState, it.HistoryErr)
	}
}

// A wrong PIN is forgotten even when another key of the file made up for it, so it isn't sent
// again for the next file (using up the YubiKey's PIN retries).
func TestWrongPINForgottenDespiteFallback(t *testing.T) {
	s, settle, path, keyFile := testSession(t)
	recipient := fakeYubiKey(t)
	o, _ := ReadOutline(path)
	ageRecipient := o.Groups[0][0]
	// The YubiKey first, so it's tried before the age key.
	os.WriteFile(path, run(t, filepath.Dir(path), keyFile, "sops", "encrypt", "--age", recipient+","+ageRecipient, "--filename-override", "s.yaml", "plain.yaml"), 0o600)
	o, _ = ReadOutline(path)
	it := &Item{Path: path, Outline: o}
	s.Items = []*Item{it}
	p := &pinPrompter{pin: "000000"}
	s.prompter = p
	s.Browse()
	s.Decrypt(it, true)
	settle()
	s.ep.mu.Lock()
	pins := len(s.ep.pins)
	s.ep.mu.Unlock()
	if pins != 0 || p.asked.Load() != 1 || it.State != Failed || !s.YubiKeyPending(it) {
		t.Fatalf("pins kept %d, asked %d, state %v %s", pins, p.asked.Load(), it.State, it.Err)
	}
}
