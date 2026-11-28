package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/getsops/sops/v3"
	"github.com/getsops/sops/v3/aes"
	"github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/cmd/sops/common"
	"github.com/getsops/sops/v3/cmd/sops/formats"
	"github.com/getsops/sops/v3/config"
	"github.com/getsops/sops/v3/keyservice"
)

// Field is one leaf value of a sops file.
type Field struct {
	// Path for display, e.g. "db.users[0].password".
	Path      string
	Value     string
	Encrypted bool
}

// Outline is what a sops file shows without decrypting: sops leaves keys (and values marked
// unencrypted) in plain text, and lists its recipients in the metadata.
type Outline struct {
	// Fields with encrypted values left empty.
	Fields     []Field
	Recipients []string
}

// Decrypted is a file's decrypted content.
type Decrypted struct {
	Fields []Field
	// MACOK is false if the file was changed outside sops.
	MACOK        bool
	LastModified time.Time
}

// load parses data with the sops store for the file's format (by its name).
func load(data []byte, name string) (*sops.Tree, error) {
	store := common.StoreForFormat(formats.FormatForPath(name), config.NewStoresConfig())
	tree, err := store.LoadEncryptedFile(data)
	if err != nil {
		return nil, err
	}
	return &tree, nil
}

// ReadOutline returns the fields and recipients of a sops file, or an error if it isn't one.
func ReadOutline(path string) (*Outline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(data), "sops") {
		return nil, fmt.Errorf("not a sops file")
	}
	tree, err := load(data, path)
	if err != nil {
		return nil, err
	}
	if tree.Metadata.MessageAuthenticationCode == "" {
		return nil, fmt.Errorf("not a sops file")
	}
	o := &Outline{Fields: fields(tree, nil)}
	for _, group := range tree.Metadata.KeyGroups {
		for _, k := range group {
			if a, ok := k.(*age.MasterKey); ok {
				o.Recipients = append(o.Recipients, a.Recipient)
			}
		}
	}
	return o, nil
}

// DecryptFile decrypts the file at path; see Decrypt.
func DecryptFile(path string, keys Keys, cache *KeyCache) (*Decrypted, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Decrypt(data, path, keys, cache)
}

// Decrypt decrypts a sops document (format from name) with sops itself; only unwrapping the
// data key goes through keys, via the in-process key service.
func Decrypt(data []byte, name string, keys Keys, cache *KeyCache) (*Decrypted, error) {
	tree, err := load(data, name)
	if err != nil {
		return nil, err
	}
	encrypted := map[string]bool{}
	for _, f := range fields(tree, nil) {
		encrypted[f.Path] = f.Encrypted
	}

	ks := &keyService{keys: keys, cache: cache}
	dataKey, err := tree.Metadata.GetDataKeyWithKeyServices([]keyservice.KeyServiceClient{ks}, nil)
	if err != nil {
		if ks.err != nil {
			return nil, ks.err
		}
		return nil, ErrNoKey
	}
	// The same steps as sops' common.DecryptTree, keeping a MAC mismatch as a flag instead
	// of an error so the values can still be shown with a warning.
	cipher := aes.NewCipher()
	mac, err := tree.Decrypt(dataKey, cipher)
	if err != nil {
		return nil, err
	}
	fileMAC, err := cipher.Decrypt(tree.Metadata.MessageAuthenticationCode, dataKey, tree.Metadata.LastModified.Format(time.RFC3339))
	return &Decrypted{
		Fields:       fields(tree, encrypted),
		MACOK:        err == nil && fileMAC == mac,
		LastModified: tree.Metadata.LastModified,
	}, nil
}

// fields flattens the tree's leaves in document order. Before decryption (encrypted == nil)
// encrypted values are detected by their ENC[…] form and left empty; after it, the flags
// come from the encrypted map.
func fields(tree *sops.Tree, encrypted map[string]bool) []Field {
	var out []Field
	var walk func(v interface{}, path string)
	walk = func(v interface{}, path string) {
		switch v := v.(type) {
		case sops.TreeBranch:
			for _, item := range v {
				if _, isComment := item.Key.(sops.Comment); isComment {
					continue
				}
				key := fmt.Sprint(item.Key)
				if path != "" {
					key = path + "." + key
				}
				walk(item.Value, key)
			}
		case []interface{}:
			for i, child := range v {
				if _, isComment := child.(sops.Comment); !isComment {
					walk(child, fmt.Sprintf("%s[%d]", path, i))
				}
			}
		default:
			f := Field{Path: path, Value: scalar(v)}
			if encrypted == nil {
				if s, ok := v.(string); ok && strings.HasPrefix(s, "ENC[") {
					f.Value, f.Encrypted = "", true
				}
			} else {
				f.Encrypted = encrypted[path]
			}
			out = append(out, f)
		}
	}
	for i, branch := range tree.Branches {
		prefix := ""
		if len(tree.Branches) > 1 {
			prefix = fmt.Sprintf("[doc %d]", i+1)
		}
		walk(branch, prefix)
	}
	return out
}

func scalar(v interface{}) string {
	switch v := v.(type) {
	case nil:
		return ""
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}
