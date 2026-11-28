// Key handling: age key files (plain or encrypted to a YubiKey) and YubiKey identities.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"filippo.io/age"
	"filippo.io/age/armor"
	"filippo.io/age/plugin"
)

// SecretKeys parses the AGE-SECRET-KEY lines of a key file. Other lines, such as a
// YubiKey plugin stub in the same file, are skipped so they never trigger hardware.
func SecretKeys(text, origin string) ([]age.Identity, error) {
	var ids []age.Identity
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "AGE-SECRET-KEY-") {
			continue
		}
		id, err := age.ParseX25519Identity(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", origin, err)
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no AGE-SECRET-KEY found in %s", origin)
	}
	return ids, nil
}

// LoadKeyFiles reads the keys of several plain key files. A missing file, or one without
// keys, is an error naming that file.
func LoadKeyFiles(paths []string) ([]age.Identity, error) {
	var ids []age.Identity
	for _, p := range paths {
		text, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		keys, err := SecretKeys(string(text), p)
		if err != nil {
			return nil, err
		}
		ids = append(ids, keys...)
	}
	return ids, nil
}

// IsEncrypted reports whether a key file is itself age-encrypted (binary or armored).
func IsEncrypted(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 34)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	return bytes.HasPrefix(head, []byte("age-encryption.org/")) || bytes.HasPrefix(head, []byte(armor.Header))
}

// UnwrapKeyFile decrypts a key file that was encrypted to unlockers (normally the YubiKey)
// and returns the age keys inside: one YubiKey touch instead of one per sops file.
func UnwrapKeyFile(path string, unlockers []age.Identity) ([]age.Identity, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var src io.Reader = bytes.NewReader(raw)
	if bytes.HasPrefix(raw, []byte(armor.Header)) {
		src = armor.NewReader(src)
	}
	r, err := age.Decrypt(src, unlockers...)
	if err != nil {
		return nil, fmt.Errorf("can't decrypt the key file: %w", err)
	}
	text, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return SecretKeys(string(text), path)
}

// KeyFileRecipients returns the public recipients (age1…) of the keys in the plain key
// files, so the app can tell which sops files they open without trying. Encrypted or
// unreadable files are skipped.
func KeyFileRecipients(paths []string) map[string]bool {
	out := map[string]bool{}
	for _, p := range paths {
		if IsEncrypted(p) {
			continue
		}
		text, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		ids, _ := SecretKeys(string(text), p)
		for _, id := range ids {
			if x, ok := id.(*age.X25519Identity); ok {
				out[x.Recipient().String()] = true
			}
		}
	}
	return out
}

// YubiKeyIdentities returns the identities of the plugged-in YubiKey(s), wired to ui for
// the plugin's PIN and touch prompts.
func YubiKeyIdentities(ui *plugin.ClientUI) ([]age.Identity, error) {
	out, err := exec.Command("age-plugin-yubikey", "--identity").Output()
	if err != nil && len(out) == 0 {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return nil, fmt.Errorf("no YubiKey identity found, is it plugged in? %s", msg)
	}
	var ids []age.Identity
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "AGE-PLUGIN-YUBIKEY-") {
			continue
		}
		id, err := plugin.NewIdentity(line, ui)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no YubiKey identity found, is it plugged in?")
	}
	return ids, nil
}
