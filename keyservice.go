package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"filippo.io/age"
	"filippo.io/age/armor"
	"github.com/getsops/sops/v3/keyservice"
	"google.golang.org/grpc"
)

// ErrNoKey means none of the given keys can open the file.
var ErrNoKey = errors.New("none of your keys can decrypt this file")

var errNotOurs = errors.New("not one of our keys")

// KeyCache holds unwrapped data keys by their encrypted form. sops keeps the same data key
// across edits, so older git versions usually reuse it without another YubiKey touch.
type KeyCache struct {
	mu   sync.Mutex
	keys map[string][]byte
}

func (c *KeyCache) get(enc string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k, ok := c.keys[enc]
	return k, ok
}

func (c *KeyCache) put(enc string, key []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.keys == nil {
		c.keys = map[string][]byte{}
	}
	c.keys[enc] = key
}

// Clear forgets every cached data key.
func (c *KeyCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.keys)
}

// Keys is a set of age identities used to unwrap sops data keys.
type Keys struct {
	Identities []age.Identity
	// YubiKey marks plugin identities: they only get stanzas for age1yubikey1… recipients,
	// so other recipients never start the plugin.
	YubiKey bool
}

// keyService is sops' key service interface implemented in-process: sops does all file
// handling and asks this to unwrap the data key, which is where the GUI's YubiKey PIN and
// touch prompts (via the age plugin UI) and the data key cache come in.
type keyService struct {
	keys  Keys
	cache *KeyCache
	// err is the first real failure (wrong PIN, timeout), as opposed to "not our key".
	err error
}

func (k *keyService) Encrypt(context.Context, *keyservice.EncryptRequest, ...grpc.CallOption) (*keyservice.EncryptResponse, error) {
	return nil, errors.New("encrypting is not supported")
}

func (k *keyService) Decrypt(_ context.Context, req *keyservice.DecryptRequest, _ ...grpc.CallOption) (*keyservice.DecryptResponse, error) {
	ageKey := req.GetKey().GetAgeKey()
	if ageKey == nil {
		return nil, errNotOurs // pgp, kms, vault, …
	}
	if key, ok := k.cache.get(string(req.Ciphertext)); ok {
		return &keyservice.DecryptResponse{Plaintext: key}, nil
	}
	if k.keys.YubiKey != strings.HasPrefix(ageKey.Recipient, "age1yubikey1") || len(k.keys.Identities) == 0 {
		return nil, errNotOurs
	}
	var src io.Reader = bytes.NewReader(req.Ciphertext)
	if bytes.HasPrefix(req.Ciphertext, []byte(armor.Header)) {
		src = armor.NewReader(src)
	}
	r, err := age.Decrypt(src, k.keys.Identities...)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if !errors.As(err, &noMatch) && k.err == nil {
			k.err = err
		}
		return nil, err
	}
	key, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	k.cache.put(string(req.Ciphertext), key)
	return &keyservice.DecryptResponse{Plaintext: key}, nil
}
