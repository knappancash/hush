// Key handling: age key files (plain or encrypted to a YubiKey) and YubiKey identities.
package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"
	"filippo.io/age/plugin"
)

// SecretKeys parses the AGE-SECRET-KEY lines (X25519 and post-quantum) of a key file. Other
// lines, such as a YubiKey plugin stub in the same file, are skipped so they never trigger
// hardware.
func SecretKeys(text, origin string) ([]age.Identity, error) {
	var ids []age.Identity
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "AGE-SECRET-KEY-") {
			continue
		}
		id, err := age.ParseIdentities(strings.NewReader(line))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", origin, err)
		}
		ids = append(ids, id...)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no AGE-SECRET-KEY found in %s", origin)
	}
	return ids, nil
}

// maxKeyFileSize bounds key files; real ones are a few hundred bytes.
const maxKeyFileSize = 64 << 10

// readKeyFile reads a key file, refusing anything but a small regular file (a FIFO or device
// would block or never end).
func readKeyFile(path string) ([]byte, error) {
	data, err := readRegular(path, maxKeyFileSize)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, unwrapPathError(err))
	}
	return data, nil
}

// LoadKeyFiles reads the keys of several plain key files. A missing file, or one without
// keys, is an error naming that file.
func LoadKeyFiles(paths []string) ([]age.Identity, error) {
	var ids []age.Identity
	for _, p := range paths {
		text, err := readKeyFile(p)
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
	head, err := readKeyFile(path)
	if err != nil {
		return false
	}
	return bytes.HasPrefix(head, []byte("age-encryption.org/")) || bytes.HasPrefix(head, []byte(armor.Header))
}

// UnwrapKeyFile decrypts a key file that was encrypted to unlockers (normally the YubiKey)
// and returns the age keys inside: one YubiKey touch instead of one per sops file.
func UnwrapKeyFile(path string, unlockers []age.Identity) ([]age.Identity, error) {
	raw, err := readKeyFile(path)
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
		text, err := readKeyFile(p)
		if err != nil {
			continue
		}
		ids, _ := SecretKeys(string(text), p)
		for _, id := range ids {
			if r := recipient(id); r != "" {
				out[r] = true
			}
		}
	}
	return out
}

// yubiKeyTimeout bounds `age-plugin-yubikey --identity`, which can hang if the smart card
// service is stuck.
const yubiKeyTimeout = 15 * time.Second

// YubiKeyIdentities returns the identities of the plugged-in YubiKey(s), wired to ui for
// the plugin's PIN and touch prompts. Cancelling ctx stops the lookup.
func YubiKeyIdentities(ctx context.Context, ui *plugin.ClientUI) ([]age.Identity, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, yubiKeyTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "age-plugin-yubikey", "--identity").Output()
	if parent.Err() != nil {
		return nil, errCancelled
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("age-plugin-yubikey didn't answer within %s; is the smart card service (pcscd) running?", yubiKeyTimeout)
	}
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

// recipient returns the public recipient (age1…) of a native age key, or "" for others.
func recipient(id age.Identity) string {
	switch id := id.(type) {
	case *age.X25519Identity:
		return id.Recipient().String()
	case *age.HybridIdentity:
		return id.Recipient().String()
	}
	return ""
}
