package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/getsops/sops/v3/keyservice"

	"filippo.io/age"
	"filippo.io/age/armor"
)

func need(t *testing.T, bins ...string) {
	for _, b := range bins {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not installed", b)
		}
	}
}

// run executes a command in dir with the test key file and fails the test on error.
func run(t *testing.T, dir, keyFile string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "SOPS_AGE_KEY_FILE="+keyFile)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, stderr.String())
	}
	return out
}

func newKey(t *testing.T, dir string) (*age.X25519Identity, string) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "keys.txt")
	if err := os.WriteFile(keyFile, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return id, keyFile
}

// A file encrypted by the real sops CLI decrypts to the same values, with the MAC verified,
// and its outline shows paths, recipients and plain values without decrypting.
func TestRoundtripWithSopsCLI(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	plain := "db:\n  user: admin\n  port: 5432\n  ratio: 0.5\n  enabled: true\n  hosts:\n    - a.example\n    - b.example\n" +
		"note_unencrypted: visible\ncert: |\n  line1\n  line2\n"
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte(plain), 0o600)
	enc := run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "--unencrypted-suffix", "_unencrypted", "plain.yaml")
	path := filepath.Join(dir, "enc.yaml")
	os.WriteFile(path, enc, 0o600)

	o, err := ReadOutline(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Fields) != 8 || o.Fields[0].Path != "db.user" || !o.Fields[0].Encrypted || o.Fields[0].Value != "" || o.Fields[6].Value != "visible" {
		t.Fatalf("outline: %+v", o.Fields)
	}
	if !reflect.DeepEqual(o.Groups, [][]string{{id.Recipient().String()}}) || o.Threshold != 1 {
		t.Fatalf("groups: %v threshold %d", o.Groups, o.Threshold)
	}
	if _, err := ReadOutline(filepath.Join(dir, "plain.yaml")); err == nil {
		t.Fatal("plain file read as sops file")
	}

	d, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	var got [][2]string
	for _, f := range d.Fields {
		got = append(got, [2]string{f.Path, f.Value})
	}
	want := [][2]string{{"db.user", "admin"}, {"db.port", "5432"}, {"db.ratio", "0.5"}, {"db.enabled", "true"},
		{"db.hosts[0]", "a.example"}, {"db.hosts[1]", "b.example"}, {"note_unencrypted", "visible"}, {"cert", "line1\nline2\n"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if d.Fields[6].Encrypted || !d.Fields[0].Encrypted {
		t.Fatal("encrypted flags wrong")
	}

	other, _ := age.GenerateX25519Identity()
	if _, err := DecryptFile(path, Keys{Age: []age.Identity{other}}, &KeyCache{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("wrong key: %v", err)
	}
	// YubiKey identities are only offered age1yubikey1 recipients, so a plain age file
	// never reaches them.
	if _, err := DecryptFile(path, Keys{YubiKey: []age.Identity{id}}, &KeyCache{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("yubikey-only keys opened an age file: %v", err)
	}
}

// Commits a sops file, changes a value twice and removes another with the sops CLI, then
// checks the history, previous values, removed fields and that the data key was unwrapped once.
func TestHistoryFromGit(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	commit := func(msg string) {
		run(t, dir, keyFile, "git", "add", "s.yaml")
		run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", msg)
	}
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("db:\n  password: first\n  user: admin\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	commit("add")
	run(t, dir, keyFile, "sops", "set", "s.yaml", `["db"]["password"]`, `"second"`)
	commit("rotate")
	run(t, dir, keyFile, "sops", "set", "s.yaml", `["db"]["password"]`, `"third"`)
	commit("rotate again")
	run(t, dir, keyFile, "sops", "unset", "s.yaml", `["db"]["user"]`)
	commit("drop user")

	keys := Keys{Age: []age.Identity{id}}
	cache := &KeyCache{}
	versions, err := LoadHistory(context.Background(), filepath.Join(dir, "s.yaml"), keys, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 4 || versions[0].Subject != "drop user" || len(versions[0].Short) >= 40 {
		t.Fatalf("versions: %d, newest %q %s", len(versions), versions[0].Subject, versions[0].Short)
	}
	if len(cache.keys) != 1 {
		t.Fatalf("data key unwrapped %d times, want once", len(cache.keys))
	}
	var prev [][2]string
	for _, p := range PreviousValues(versions, `["db","password"]`, "third") {
		prev = append(prev, [2]string{p.Value, p.Version.Subject})
	}
	if !reflect.DeepEqual(prev, [][2]string{{"second", "rotate"}, {"first", "add"}}) {
		t.Fatalf("previous: %v", prev)
	}
	current, err := DecryptFile(filepath.Join(dir, "s.yaml"), keys, cache)
	if err != nil {
		t.Fatal(err)
	}
	removed := RemovedFields(versions, current.Fields)
	if len(removed) != 1 || removed[0].Path != "db.user" || removed[0].Value != "admin" ||
		removed[0].RemovedIn == nil || removed[0].RemovedIn.Subject != "drop user" || len(removed[0].Earlier) != 0 {
		t.Fatalf("removed: %+v", removed)
	}
}

// A key file encrypted to another identity (standing in for the YubiKey) unwraps to the
// keys inside, in binary and armored form; plain files load together; recipients skip
// encrypted files.
func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	inner, _ := age.GenerateX25519Identity()
	unlocker, _ := age.GenerateX25519Identity()
	keyFile := "# created: now\n" + inner.String() + "\nAGE-PLUGIN-YUBIKEY-1ABC\n"
	plain := filepath.Join(dir, "keys.txt")
	os.WriteFile(plain, []byte(keyFile), 0o600)

	encrypt := func(name string, armored bool) string {
		var buf bytes.Buffer
		var dst interface {
			Write([]byte) (int, error)
			Close() error
		} = nopCloser{&buf}
		if armored {
			dst = armor.NewWriter(&buf)
		}
		w, _ := age.Encrypt(dst, unlocker.Recipient())
		w.Write([]byte(keyFile))
		w.Close()
		dst.Close()
		p := filepath.Join(dir, name)
		os.WriteFile(p, buf.Bytes(), 0o600)
		return p
	}
	binary, armored := encrypt("keys.age", false), encrypt("keys.asc", true)

	if IsEncrypted(plain) || !IsEncrypted(binary) || !IsEncrypted(armored) {
		t.Fatal("encryption detection wrong")
	}
	for _, p := range []string{binary, armored} {
		ids, err := UnwrapKeyFile(p, []age.Identity{unlocker})
		if err != nil || len(ids) != 1 {
			t.Fatalf("%s: %v %v", p, ids, err)
		}
	}
	wrong, _ := age.GenerateX25519Identity()
	if _, err := UnwrapKeyFile(binary, []age.Identity{wrong}); err == nil {
		t.Fatal("unwrapped with the wrong key")
	}

	second := filepath.Join(dir, "second.txt")
	other, _ := age.GenerateX25519Identity()
	os.WriteFile(second, []byte(other.String()+"\n"), 0o600)
	if ids, err := LoadKeyFiles([]string{plain, second}); err != nil || len(ids) != 2 {
		t.Fatalf("load: %v %v", ids, err)
	}
	if _, err := LoadKeyFiles([]string{filepath.Join(dir, "missing.txt")}); err == nil {
		t.Fatal("missing key file accepted")
	}
	if got := KeyFileRecipients([]string{plain, binary}); !reflect.DeepEqual(got, map[string]bool{inner.Recipient().String(): true}) {
		t.Fatalf("recipients: %v", got)
	}
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func TestActionHelpers(t *testing.T) {
	if got := fileURI("/home/a b/ü.yaml"); got != "file:///home/a%20b/%C3%BC.yaml" {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(execFlag("/usr/bin/ghostty"), []string{"-e"}) || execFlag("kitty") != nil {
		t.Fatal("exec flags")
	}
	if !reflect.DeepEqual(cwdFlag("ghostty", "/x"), []string{"--gtk-single-instance=false", "--working-directory=/x"}) {
		t.Fatal("ghostty cwd flag")
	}
}

// Other formats sops supports are read the same way (format by extension).
func TestOtherFormats(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	for name, plain := range map[string]string{
		"app.env":  "DB_PASSWORD=hunter2\nAPI_KEY=abc\n",
		"app.json": `{"db": {"password": "hunter2"}, "port": 5432}`,
		"app.ini":  "[db]\npassword = hunter2\n",
	} {
		os.WriteFile(filepath.Join(dir, "plain-"+name), []byte(plain), 0o600)
		enc := run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "--filename-override", name, "plain-"+name)
		path := filepath.Join(dir, name)
		os.WriteFile(path, enc, 0o600)
		o, err := ReadOutline(path)
		if err != nil || len(o.Fields) == 0 {
			t.Fatalf("%s outline: %v %v", name, o, err)
		}
		d, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		values := map[string]string{}
		for _, f := range d.Fields {
			values[f.Path] = f.Value
		}
		if values["DB_PASSWORD"] != "hunter2" && values["db.password"] != "hunter2" {
			t.Fatalf("%s: %v", name, values)
		}
	}
}

// A file split over two key groups (Shamir, threshold 2) opens when both groups' keys are
// available, and not with only one of them.
func TestKeyGroups(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	one, _ := age.GenerateX25519Identity()
	two, _ := age.GenerateX25519Identity()
	_, keyFile := newKey(t, dir)
	cfg := "creation_rules:\n  - shamir_threshold: 2\n    key_groups:\n      - age: [" + one.Recipient().String() + "]\n      - age: [" + two.Recipient().String() + "]\n"
	os.WriteFile(filepath.Join(dir, ".sops.yaml"), []byte(cfg), 0o600)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("token: shared\n"), 0o600)
	path := filepath.Join(dir, "split.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--filename-override", "split.yaml", "plain.yaml"), 0o600)

	d, err := DecryptFile(path, Keys{Age: []age.Identity{one, two}}, &KeyCache{})
	if err != nil || len(d.Fields) != 1 || d.Fields[0].Value != "shared" {
		t.Fatalf("both groups: %v %+v", err, d)
	}
	if _, err := DecryptFile(path, Keys{Age: []age.Identity{one}}, &KeyCache{}); err == nil {
		t.Fatal("opened with only one of two required key groups")
	}
	o, err := ReadOutline(path)
	if err != nil || len(o.Groups) != 2 || o.Threshold != 2 {
		t.Fatalf("outline: %v %+v", err, o)
	}
	if o.Opens(func(r string) bool { return r == one.Recipient().String() }) || !o.Opens(func(string) bool { return true }) {
		t.Fatal("outline threshold")
	}
}

// Each recipient goes only to its own set of keys: YubiKey recipients to the YubiKey ones,
// others to the age keys.
func TestKeyDispatchByRecipient(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	var buf bytes.Buffer
	w, _ := age.Encrypt(&buf, id.Recipient())
	w.Write([]byte("0123456789abcdef0123456789abcdef"))
	w.Close()
	req := func(recipient string) *keyservice.DecryptRequest {
		return &keyservice.DecryptRequest{
			Key:        &keyservice.Key{KeyType: &keyservice.Key_AgeKey{AgeKey: &keyservice.AgeKey{Recipient: recipient}}},
			Ciphertext: buf.Bytes(),
		}
	}
	yubikey := "age1yubikey1qwk0hmvx977fpwa3a7rgu657zyqrg7dlutpr6azaptm3l9qtq036z5lhd2s"
	for _, c := range []struct {
		keys      Keys
		recipient string
		ok        bool
	}{
		{Keys{Age: []age.Identity{id}}, id.Recipient().String(), true},
		{Keys{YubiKey: []age.Identity{id}}, id.Recipient().String(), false},
		{Keys{YubiKey: []age.Identity{id}}, yubikey, true},
		{Keys{Age: []age.Identity{id}}, yubikey, false},
	} {
		ks := &keyService{keys: c.keys, cache: &KeyCache{}}
		_, err := ks.Decrypt(context.Background(), req(c.recipient))
		if (err == nil) != c.ok {
			t.Errorf("keys %+v recipient %s: err %v", c.keys, c.recipient[:16], err)
		}
	}
}

// Field IDs: a key containing a dot and a nested key with the same dotted path, and a key named "[0]"
// and a list item, stay separate fields.
func TestFieldIDsAndIntegrity(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("\"db.password\": literal\ndb:\n  password: nested\nl:\n  \"[0]\": key\nm:\n  - item\n"), 0o600)
	path := filepath.Join(dir, "s.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	d, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Fields) != 4 || d.Fields[0].ID == d.Fields[1].ID || d.Fields[0].Value != "literal" || d.Fields[1].Value != "nested" {
		t.Fatalf("fields %+v", d.Fields)
	}
	if d.Fields[2].ID != `["l","[0]"]` || d.Fields[3].ID != `["m",0]` {
		t.Fatalf("ids %q %q", d.Fields[2].ID, d.Fields[3].ID)
	}
	// A file changed outside sops (its MAC no longer matches) is refused, like sops does.
	data, _ := os.ReadFile(path)
	os.WriteFile(path, bytes.Replace(data, []byte("mac: ENC[AES256_GCM,data:"), []byte("mac: ENC[AES256_GCM,data:AAAA"), 1), 0o600)
	if _, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{}); !errors.Is(err, errIntegrity) {
		t.Fatalf("tampered file: %v", err)
	}
}

// A committed version whose MAC doesn't verify is left out of field history, and a removal
// isn't credited to it.
func TestHistorySkipsUnverifiedVersions(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	commit := func(msg string) {
		run(t, dir, keyFile, "git", "add", "s.yaml")
		run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", msg)
	}
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("token: first\nold: gone\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	commit("add")
	run(t, dir, keyFile, "sops", "set", "s.yaml", `["token"]`, `"tampered"`)
	run(t, dir, keyFile, "sops", "unset", "s.yaml", `["old"]`)
	data, _ := os.ReadFile(filepath.Join(dir, "s.yaml"))
	data = bytes.Replace(data, []byte("mac: ENC[AES256_GCM,data:"), []byte("mac: ENC[AES256_GCM,data:AAAA"), 1)
	os.WriteFile(filepath.Join(dir, "s.yaml"), data, 0o600)
	commit("tamper")
	os.WriteFile(filepath.Join(dir, "s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "--filename-override", "s.yaml", filepath.Join(dir, "plain.yaml")), 0o600)
	run(t, dir, keyFile, "sops", "set", "s.yaml", `["token"]`, `"third"`)
	run(t, dir, keyFile, "sops", "unset", "s.yaml", `["old"]`)
	commit("fix")

	keys := Keys{Age: []age.Identity{id}}
	versions, err := LoadHistory(context.Background(), filepath.Join(dir, "s.yaml"), keys, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 || !errors.Is(versions[1].Err, errIntegrity) || versions[0].Err != nil || versions[2].Err != nil {
		t.Fatalf("versions: %d, errs %v %v %v", len(versions), versions[0].Err, versions[1].Err, versions[2].Err)
	}
	current, _ := DecryptFile(filepath.Join(dir, "s.yaml"), keys, &KeyCache{})
	h := summarize(versions, current.Fields)
	var prev []string
	for _, p := range h.Previous[`["token"]`] {
		prev = append(prev, p.Value)
	}
	if !reflect.DeepEqual(prev, []string{"first"}) {
		t.Fatalf("previous token values %v (the tampered one must not appear)", prev)
	}
	if len(h.Removed) != 1 || h.Removed[0].Path != "old" || h.Removed[0].RemovedIn != nil || h.Removed[0].SinceLastCommit || h.Unreadable != 1 {
		t.Fatalf("removed %+v unreadable %d", h.Removed, h.Unreadable)
	}
}

// Post-quantum age keys are read from key files and open files encrypted to them.
func TestPostQuantumKeys(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "keys.txt")
	os.WriteFile(keyFile, []byte("# pq\n"+id.String()+"\n"), 0o600)
	ids, err := LoadKeyFiles([]string{keyFile})
	if err != nil || len(ids) != 1 {
		t.Fatalf("LoadKeyFiles: %v %v", ids, err)
	}
	r := id.Recipient().String()
	if !KeyFileRecipients([]string{keyFile})[r] {
		t.Fatalf("recipient %s missing", r)
	}
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("token: pq\n"), 0o600)
	path := filepath.Join(dir, "s.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--age", r, "plain.yaml"), 0o600)
	d, err := DecryptFile(path, Keys{Age: ids}, &KeyCache{})
	if err != nil || d.Fields[0].Value != "pq" {
		t.Fatalf("decrypt: %+v %v", d, err)
	}
}

// failingIdentity fails like a wrong YubiKey PIN, counting how often it was asked.
type failingIdentity struct{ calls int }

func (f *failingIdentity) Unwrap([]*age.Stanza) ([]byte, error) {
	f.calls++
	return nil, errors.New("wrong PIN")
}

// After a YubiKey failure, further YubiKey stanzas of the same file aren't tried, so a wrong
// PIN isn't sent again; age keys still are.
func TestYubiKeyFailureNotRetried(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	var buf bytes.Buffer
	w, _ := age.Encrypt(&buf, id.Recipient())
	w.Write([]byte("0123456789abcdef0123456789abcdef"))
	w.Close()
	req := func(recipient string) *keyservice.DecryptRequest {
		return &keyservice.DecryptRequest{
			Key:        &keyservice.Key{KeyType: &keyservice.Key_AgeKey{AgeKey: &keyservice.AgeKey{Recipient: recipient}}},
			Ciphertext: buf.Bytes(),
		}
	}
	yubikey := "age1yubikey1qwk0hmvx977fpwa3a7rgu657zyqrg7dlutpr6azaptm3l9qtq036z5lhd2s"
	bad := &failingIdentity{}
	ks := &keyService{keys: Keys{Age: []age.Identity{id}, YubiKey: []age.Identity{bad}}, cache: &KeyCache{}}
	for range 2 {
		ks.Decrypt(context.Background(), req(yubikey))
	}
	if bad.calls != 1 {
		t.Fatalf("YubiKey asked %d times after a failure", bad.calls)
	}
	var ke *keyError
	if !errors.As(ks.err, &ke) {
		t.Fatalf("failure not recorded as a key error: %v", ks.err)
	}
	if _, err := ks.Decrypt(context.Background(), req(id.Recipient().String())); err != nil {
		t.Fatalf("age key not tried after the YubiKey failed: %v", err)
	}
}

// A key failure while loading history stops it, instead of asking again (or replaying a
// wrong PIN) for every older commit.
func TestHistoryStopsOnKeyError(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: one\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	for i, v := range []string{"two", "three"} {
		run(t, dir, keyFile, "git", "add", "s.yaml")
		run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c"+string(rune('0'+i)))
		run(t, dir, keyFile, "sops", "rotate", "-i", "s.yaml") // new data key: no cache hits
		run(t, dir, keyFile, "sops", "set", "s.yaml", `["a"]`, `"`+v+`"`)
	}
	run(t, dir, keyFile, "git", "add", "s.yaml")
	run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "last")

	bad := &failingIdentity{}
	_, err := LoadHistory(context.Background(), filepath.Join(dir, "s.yaml"), Keys{Age: []age.Identity{bad}}, &KeyCache{})
	var ke *keyError
	if !errors.As(err, &ke) || bad.calls != 1 {
		t.Fatalf("err %v after %d attempts", err, bad.calls)
	}
}

// History works for file names git would quote (non-ASCII, tabs) or that start with a
// space, across a rename.
func TestHistoryUnusualNames(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: one\n"), 0o600)
	old := filepath.Join(dir, " geheimnis-ä\t.yaml")
	os.WriteFile(old, run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "--filename-override", "s.yaml", "plain.yaml"), 0o600)
	run(t, dir, keyFile, "git", "add", ".")
	run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "add")
	path := filepath.Join(dir, "über \"neu\".yaml")
	run(t, dir, keyFile, "git", "mv", old, path)
	run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "rename")
	versions, err := LoadHistory(context.Background(), path, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil || len(versions) != 2 || versions[0].Err != nil || versions[1].Err != nil {
		t.Fatalf("versions %+v err %v", versions, err)
	}
}

// History works for a relative path (the default folder is the working directory).
func TestHistoryRelativePath(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: one\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "..s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "--filename-override", "s.yaml", "plain.yaml"), 0o600)
	run(t, dir, keyFile, "git", "add", ".")
	run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "add")
	t.Chdir(dir)
	versions, err := LoadHistory(context.Background(), "..s.yaml", Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil || len(versions) != 1 || versions[0].Err != nil {
		t.Fatalf("versions %+v err %v", versions, err)
	}
}

// A key file that isn't a regular file (here a FIFO, which would block forever) is refused.
func TestKeyFileNotRegular(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "keys.txt")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	if _, err := LoadKeyFiles([]string{fifo}); err == nil {
		t.Fatal("read a FIFO as a key file")
	}
	if IsEncrypted(fifo) || len(KeyFileRecipients([]string{fifo})) != 0 {
		t.Fatal("FIFO treated as a key file")
	}
}

// A value sops' rules leave unencrypted isn't taken as encrypted once decrypted, even if it
// looks like sops ciphertext.
func TestUnencryptedLookalike(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("note_unencrypted: ENC[not really]\nsecret: x\n"), 0o600)
	path := filepath.Join(dir, "s.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--unencrypted-suffix", "_unencrypted", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	d, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Fields) != 2 || d.Fields[0].Encrypted || d.Fields[0].Value != "ENC[not really]" || !d.Fields[1].Encrypted {
		t.Fatalf("fields %+v", d.Fields)
	}
}

// Comments in a YAML list don't count as items, so adding one doesn't renumber the items
// (which would break their history).
func TestListComments(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("hosts:\n  # the first one\n  - a\n  - b\n"), 0o600)
	path := filepath.Join(dir, "s.yaml")
	os.WriteFile(path, run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	d, err := DecryptFile(path, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Fields) != 2 || d.Fields[0].Path != "hosts[0]" || d.Fields[0].ID != `["hosts",0]` || d.Fields[1].Value != "b" {
		t.Fatalf("fields %+v", d.Fields)
	}
}

// A file name is taken literally (not as a pattern matching other files), and odd characters
// in commit subjects don't confuse the log.
func TestHistoryLiteralNames(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	run(t, dir, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: one\n"), 0o600)
	enc := run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml")
	commit := func(name, subject string) {
		os.WriteFile(filepath.Join(dir, name), enc, 0o600)
		run(t, dir, keyFile, "git", "add", name)
		run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", subject)
	}
	commit("x*.yaml", "odd \x1e subject \x1f here")
	commit("xy.yaml", "other file")
	versions, err := LoadHistory(context.Background(), filepath.Join(dir, "x*.yaml"), Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil || len(versions) != 1 || versions[0].Err != nil || versions[0].Subject != "odd \x1e subject \x1f here" {
		t.Fatalf("versions %+v err %v", versions, err)
	}
}

// Which editor commands need a terminal, and which key file `sops edit` is pointed at.
func TestEditCommands(t *testing.T) {
	for editor, want := range map[string]bool{"nvim": true, "/usr/bin/vim": true, "code --wait": false, "emacs -nw": true, "emacs": false} {
		if inTerminal(strings.Fields(editor)) != want {
			t.Errorf("%s: in terminal = %v", editor, !want)
		}
	}
	enc := func(f string) bool { return strings.HasSuffix(f, ".age") }
	for _, c := range []struct {
		env   string
		files []string
		want  string
	}{
		{"", []string{"/k.txt"}, "/k.txt"},
		{"", []string{"/k.txt", "/yubi.age"}, "/k.txt"},
		{"", []string{"/a.txt", "/b.txt"}, ""}, // several: sops' own configuration
		{"/env.txt", []string{"/k.txt"}, ""},   // already set
		{"", []string{"/yubi.age"}, ""},
	} {
		if got := sopsKeyFile(c.env, c.files, enc); got != c.want {
			t.Errorf("%q %v: %q", c.env, c.files, got)
		}
	}
}

// History follows a scanned link to the file it points to, also in another repository.
func TestHistoryThroughLink(t *testing.T) {
	need(t, "sops", "git")
	dir := t.TempDir()
	id, keyFile := newKey(t, dir)
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o700)
	run(t, repo, keyFile, "git", "init", "-q")
	os.WriteFile(filepath.Join(dir, "plain.yaml"), []byte("a: one\n"), 0o600)
	os.WriteFile(filepath.Join(repo, "s.yaml"), run(t, dir, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml"), 0o600)
	run(t, repo, keyFile, "git", "add", ".")
	run(t, repo, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "add")
	link := filepath.Join(dir, "elsewhere", "s.yaml") // not in a repository
	os.MkdirAll(filepath.Dir(link), 0o700)
	os.Symlink(filepath.Join(repo, "s.yaml"), link)
	versions, err := LoadHistory(context.Background(), link, Keys{Age: []age.Identity{id}}, &KeyCache{})
	if err != nil || len(versions) != 1 || versions[0].Err != nil {
		t.Fatalf("versions %+v err %v", versions, err)
	}
}
