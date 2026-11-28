package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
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
	// ID identifies the field unambiguously: its path as a JSON array of keys (strings) and
	// indexes (numbers), so a key containing a dot or named "[0]" isn't confused with a
	// nested key or a list item.
	ID string
	// Path for display, e.g. "db.users[0].password".
	Path      string
	Value     string
	Encrypted bool
}

// maxFileSize is the largest sops file read (also for versions from git history).
const maxFileSize = 1 << 20

// errTooLarge: a file over the size limit.
var errTooLarge = errors.New("larger than")

// errNotSops marks files that aren't sops documents (skipped quietly when scanning).
var errNotSops = errors.New("not a sops file")

// looksLikeSops: sops metadata is a "sops" section that always has a MAC and a modification
// time. Files without those words are skipped without parsing.
func looksLikeSops(data []byte) bool {
	return bytes.Contains(data, []byte("sops")) && bytes.Contains(data, []byte("lastmodified")) && bytes.Contains(data, []byte("mac"))
}

// sopsTail reports whether the end of a file (where sops writes its metadata) looks like sops.
func sopsTail(path string) bool {
	f, fi, err := openRegular(path)
	if err != nil {
		return false
	}
	defer f.Close()
	tail := make([]byte, 64<<10)
	n, _ := f.ReadAt(tail, max(0, fi.Size()-int64(len(tail))))
	return looksLikeSops(tail[:n])
}

// readLimited reads a sops file, refusing ones larger than maxFileSize.
func readLimited(path string) ([]byte, error) { return readRegular(path, maxFileSize) }

// openRegular opens a regular file without blocking, checking its type once open, so a FIFO
// or device (also behind a link, or swapped in meanwhile) can't stall the caller.
func openRegular(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// readRegular reads a regular file (see openRegular) of at most limit bytes; a file growing
// meanwhile can't get past the limit.
func readRegular(path string, limit int) ([]byte, error) {
	f, _, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%w %s", errTooLarge, sizeText(limit))
	}
	return data, nil
}

// sizeText formats a byte count for messages.
func sizeText(n int) string {
	if n >= 1<<20 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}

// Outline is what a sops file shows without decrypting: sops leaves keys (and values marked
// unencrypted) in plain text, and lists its recipients in the metadata.
type Outline struct {
	// Fields with encrypted values left empty.
	Fields []Field
	// Age recipients of each key group, and how many groups are needed to decrypt.
	Groups    [][]string
	Threshold int
}

// Opens reports whether keys for the recipients that have reports true cover enough key groups.
func (o *Outline) Opens(have func(recipient string) bool) bool {
	n := 0
	for _, g := range o.Groups {
		if slices.ContainsFunc(g, have) {
			n++
		}
	}
	return n > 0 && n >= o.Threshold
}

// Decrypted is a file's decrypted content, its integrity verified.
type Decrypted struct {
	Fields       []Field
	LastModified time.Time
}

// errIntegrity: the values don't match the file's MAC, so it was changed outside sops. Like
// sops, such a file isn't shown.
var errIntegrity = errors.New("integrity check failed: the file was changed outside sops")

// load parses data with the sops store for the file's format (by its name).
func load(data []byte, name string) (*sops.Tree, error) {
	store := common.StoreForFormat(formats.FormatForPath(name), config.NewStoresConfig())
	tree, err := store.LoadEncryptedFile(data)
	if err != nil {
		return nil, err
	}
	return &tree, nil
}

// ReadOutline returns the fields and recipients of a sops file. Files that aren't sops
// documents give errNotSops; other errors mean a sops file that couldn't be read.
func ReadOutline(path string) (*Outline, error) {
	data, err := readLimited(path)
	if errors.Is(err, errTooLarge) && !sopsTail(path) {
		return nil, errNotSops // a big file of another kind (package-lock.json, …)
	}
	if err != nil {
		return nil, err
	}
	if !looksLikeSops(data) {
		return nil, errNotSops
	}
	tree, err := load(data, path)
	if errors.Is(err, sops.MetadataNotFound) {
		return nil, errNotSops
	}
	if err != nil {
		return nil, err
	}
	if tree.Metadata.MessageAuthenticationCode == "" {
		return nil, errNotSops
	}
	// Like sops: with several key groups and no threshold, all of them are needed.
	// Before decrypting, values in the encrypted form are taken as encrypted (and hidden).
	o := &Outline{Fields: fields(tree), Threshold: tree.Metadata.ShamirThreshold}
	for i, f := range o.Fields {
		if f.Encrypted {
			o.Fields[i].Value = ""
		}
	}
	if o.Threshold == 0 {
		o.Threshold = len(tree.Metadata.KeyGroups)
	}
	for _, group := range tree.Metadata.KeyGroups {
		var g []string
		for _, k := range group {
			if a, ok := k.(*age.MasterKey); ok {
				g = append(g, a.Recipient)
			}
		}
		o.Groups = append(o.Groups, g)
	}
	return o, nil
}

// DecryptFile decrypts the file at path; see Decrypt.
func DecryptFile(path string, keys Keys, cache *KeyCache) (*Decrypted, error) {
	data, err := readLimited(path)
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
	before := map[string]string{}
	for _, f := range fields(tree) {
		before[f.ID] = f.Value
	}

	ks := &keyService{keys: keys, cache: cache}
	dataKey, err := tree.Metadata.GetDataKeyWithKeyServices([]keyservice.KeyServiceClient{ks}, nil)
	if err != nil {
		if ks.err != nil {
			return nil, ks.err
		}
		return nil, ErrNoKey
	}
	// A YubiKey failure (likely a wrong PIN) counts even if other keys made up for it, so the
	// PIN is forgotten instead of being sent again for the next file.
	if ke := (*keyError)(nil); errors.As(ks.err, &ke) && ke.yubiKey {
		return nil, ks.err
	}
	// The same steps as sops' common.DecryptTree.
	cipher := aes.NewCipher()
	mac, err := tree.Decrypt(dataKey, cipher)
	if err != nil {
		return nil, err
	}
	fileMAC, err := cipher.Decrypt(tree.Metadata.MessageAuthenticationCode, dataKey, tree.Metadata.LastModified.Format(time.RFC3339))
	if err != nil || fileMAC != mac {
		return nil, errIntegrity
	}
	// Exactly the values sops decrypted changed (a value its rules leave unencrypted stays
	// as it was, even if it happens to look like ENC[…]).
	out := fields(tree)
	for i, f := range out {
		out[i].Encrypted = before[f.ID] != f.Value
	}
	return &Decrypted{Fields: out, LastModified: tree.Metadata.LastModified}, nil
}

// fields flattens the tree's leaves in document order, flagging values in sops' encrypted
// form (ENC[…]) as encrypted.
func fields(tree *sops.Tree) []Field {
	var out []Field
	var walk func(v interface{}, segs []any, path string)
	walk = func(v interface{}, segs []any, path string) {
		switch v := v.(type) {
		case sops.TreeBranch:
			for _, item := range v {
				if _, isComment := item.Key.(sops.Comment); isComment {
					continue
				}
				key := fmt.Sprint(item.Key)
				childPath := key
				if path != "" {
					childPath = path + "." + key
				}
				walk(item.Value, append(segs[:len(segs):len(segs)], key), childPath)
			}
		case []interface{}:
			// Comments in a YAML list are entries of the slice; they don't count as items.
			i := 0
			for _, child := range v {
				if _, isComment := child.(sops.Comment); !isComment {
					walk(child, append(segs[:len(segs):len(segs)], i), fmt.Sprintf("%s[%d]", path, i))
					i++
				}
			}
		default:
			b, _ := json.Marshal(segs)
			id := string(b)
			s, isString := v.(string)
			out = append(out, Field{ID: id, Path: path, Value: scalar(v), Encrypted: isString && strings.HasPrefix(s, "ENC[")})
		}
	}
	for i, branch := range tree.Branches {
		// With several documents, the document's number comes first (a document's own top
		// level is always keys, so it can't be confused with an index).
		var segs []any
		prefix := ""
		if len(tree.Branches) > 1 {
			segs, prefix = []any{i + 1}, fmt.Sprintf("[doc %d]", i+1)
		}
		walk(branch, segs, prefix)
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
