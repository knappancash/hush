package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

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
	if !reflect.DeepEqual(o.Recipients, []string{id.Recipient().String()}) {
		t.Fatalf("recipients: %v", o.Recipients)
	}
	if _, err := ReadOutline(filepath.Join(dir, "plain.yaml")); err == nil {
		t.Fatal("plain file read as sops file")
	}

	d, err := DecryptFile(path, Keys{Identities: []age.Identity{id}}, &KeyCache{})
	if err != nil {
		t.Fatal(err)
	}
	if !d.MACOK {
		t.Fatal("MAC not verified")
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
	if _, err := DecryptFile(path, Keys{Identities: []age.Identity{other}}, &KeyCache{}); !errors.Is(err, ErrNoKey) {
		t.Fatalf("wrong key: %v", err)
	}
	// YubiKey identities are only offered age1yubikey1 recipients, so a plain age file
	// never reaches them.
	if _, err := DecryptFile(path, Keys{Identities: []age.Identity{id}, YubiKey: true}, &KeyCache{}); !errors.Is(err, ErrNoKey) {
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

	keys := Keys{Identities: []age.Identity{id}}
	cache := &KeyCache{}
	versions, err := LoadHistory(filepath.Join(dir, "s.yaml"), keys, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 4 || versions[0].Subject != "drop user" {
		t.Fatalf("versions: %d, newest %q", len(versions), versions[0].Subject)
	}
	if len(cache.keys) != 1 {
		t.Fatalf("data key unwrapped %d times, want once", len(cache.keys))
	}
	var prev [][2]string
	for _, p := range PreviousValues(versions, "db.password", "third") {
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
