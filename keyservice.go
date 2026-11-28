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

// keyError is a real failure unwrapping a data key (wrong PIN, cancelled prompt, YubiKey
// gone), as opposed to none of the keys matching.
type keyError struct {
	err     error
	yubiKey bool // the failure came from the YubiKey
}

func (e *keyError) Error() string { return e.err.Error() }
func (e *keyError) Unwrap() error { return e.err }

// KeyCache holds unwrapped data keys by their encrypted form. sops keeps the same data key
// across edits, so older git versions usually reuse it without another YubiKey touch.
// Once closed it stays empty, so work still running from a locked session can't refill it.
type KeyCache struct {
	mu     sync.Mutex
	keys   map[string][]byte
	closed bool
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
	if c.closed {
		return
	}
	if c.keys == nil {
		c.keys = map[string][]byte{}
	}
	c.keys[enc] = key
}

// Close forgets every cached data key and stops caching new ones.
func (c *KeyCache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.keys)
	c.closed = true
}

// Keys are the identities used to unwrap sops data keys. Each recipient only goes to the
// matching set: age1yubikey1… recipients to the YubiKey, all others to the age keys. So other
// recipients never start the YubiKey plugin, and a file whose key groups need both (Shamir)
// can still be opened in one go.
type Keys struct {
	Age     []age.Identity
	YubiKey []age.Identity
}

// IsYubiKeyRecipient reports whether an age recipient belongs to a YubiKey.
func IsYubiKeyRecipient(r string) bool { return strings.HasPrefix(r, "age1yubikey1") }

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
	ids := k.keys.Age
	if IsYubiKeyRecipient(ageKey.Recipient) {
		// After a failure (likely a wrong PIN), don't try further YubiKey stanzas: the
		// plugin would get the same PIN again and could use up the YubiKey's PIN retries.
		if k.err != nil {
			return nil, errNotOurs
		}
		ids = k.keys.YubiKey
	}
	if len(ids) == 0 {
		return nil, errNotOurs
	}
	var src io.Reader = bytes.NewReader(req.Ciphertext)
	if bytes.HasPrefix(req.Ciphertext, []byte(armor.Header)) {
		src = armor.NewReader(src)
	}
	r, err := age.Decrypt(src, ids...)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if !errors.As(err, &noMatch) && k.err == nil {
			k.err = &keyError{err, IsYubiKeyRecipient(ageKey.Recipient)}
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
