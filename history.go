package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// maxCommits bounds how many commits are read per file.
const maxCommits = 200

// errNoRepo: the file isn't in a git repository, so there's no history to load.
var errNoRepo = errors.New("not in a git repository")

// Version is a committed version of a sops file.
type Version struct {
	Short   string
	Date    string // author date, "YYYY-MM-DD HH:MM"
	Author  string
	Subject string
	// Fields by ID with their display paths in document order; Err if this version couldn't
	// be decrypted or failed its integrity check (then it's left out of field history).
	Fields map[string]string
	IDs    []string
	Paths  map[string]string
	Err    error
}

func (v *Version) value(id string) (string, bool) {
	if v.Err != nil {
		return "", false
	}
	val, ok := v.Fields[id]
	return val, ok
}

// Previous is a value a field had before, with the oldest commit that set it.
type Previous struct {
	Value   string
	Version *Version
}

// Removed is a field present in some commit but not in the current file.
type Removed struct {
	ID   string
	Path string
	// Value it had in the newest commit that still contained it.
	Value string
	// RemovedIn is the oldest verified commit without it; nil if it was removed after the
	// last commit (SinceLastCommit) or the commits in between couldn't be verified.
	RemovedIn       *Version
	SinceLastCommit bool
	// Earlier values, before Value.
	Earlier []Previous
}

// History is an item's loaded git history, with the per-field summaries the UI shows.
type History struct {
	Versions []*Version
	// Previous values by field ID, and fields that only exist in earlier commits.
	Previous map[string][]Previous
	Removed  []Removed
	// Unreadable counts versions that couldn't be decrypted or verified.
	Unreadable int
}

// summarize computes the per-field history against the current fields once, instead of on
// every frame.
func summarize(versions []*Version, current []Field) *History {
	h := &History{Versions: versions, Previous: map[string][]Previous{}}
	for _, f := range current {
		if p := PreviousValues(versions, f.ID, f.Value); len(p) > 0 {
			h.Previous[f.ID] = p
		}
	}
	h.Removed = RemovedFields(versions, current)
	for _, v := range versions {
		if v.Err != nil {
			h.Unreadable++
		}
	}
	return h
}

// LoadHistory returns the committed versions of path, newest first, following renames.
// Cancelling ctx (on lock) stops it between commits and stops the git commands.
// Each is decrypted with sops; the shared cache means they usually reuse the data key.
func LoadHistory(ctx context.Context, path string, keys Keys, cache *KeyCache) ([]*Version, error) {
	// The history is the linked-to file's (a scanned link may point into another repository).
	abs, err := filepath.Abs(path)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if err != nil {
		return nil, err
	}
	root, err := git(ctx, filepath.Dir(abs), "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, errNoRepo
	}
	root = strings.TrimSpace(root)
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(realRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("file is outside its git repository")
	}

	// --raw gives each commit's blob of the file and its name then (it may have been renamed
	// since). -z: names come out as they are, not quoted, and everything ends in a NUL:
	// "<fields>\x00\n:<modes> <old blob> <new blob> <status>\x00<name>\x00[<new name>\x00]".
	// The number of names follows from the status, so neither names nor subjects can be
	// mistaken for anything else. (Blob names are abbreviated like commits; cat-file takes
	// them.) --literal-pathspecs: the name is a name, not a pattern.
	log, err := git(ctx, root, "--literal-pathspecs", "log", "--follow", "-z", "--raw", "-n", strconv.Itoa(maxCommits),
		"--format=%H%x1f%h%x1f%aI%x1f%an%x1f%s", "--", rel)
	if err != nil {
		return nil, err
	}
	type commit struct {
		header []string // full hash, short hash, date, author, subject
		blob   string
		names  []string
	}
	var commits []*commit
	names := 0 // names still to come for the current change
	for _, tok := range strings.Split(log, "\x00") {
		t := strings.TrimPrefix(tok, "\n")
		switch {
		case names > 0:
			commits[len(commits)-1].names = append(commits[len(commits)-1].names, tok)
			names--
		case isCommitLine(t):
			commits = append(commits, &commit{header: strings.SplitN(t, "\x1f", 5)})
		case strings.HasPrefix(t, ":") && len(commits) > 0:
			if f := strings.Fields(t); len(f) == 5 {
				commits[len(commits)-1].blob = f[3]
				names = 1
				if f[4][0] == 'R' || f[4][0] == 'C' { // renamed or copied: old and new name
					names = 2
				}
			}
		}
	}

	// All versions are read through one git process rather than one or two per commit.
	blobs, err := newBlobReader(ctx, root)
	if err != nil {
		return nil, err
	}
	defer blobs.close()
	var versions []*Version
	// name is the file's name as of the commit being read: from the commit's own change of
	// the file, else (a merge) carried over from the newer commit, or from before a rename.
	name := rel
	for _, c := range commits {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(c.header) != 5 {
			continue
		}
		object, older := c.blob, ""
		if len(c.names) > 0 {
			name, older = c.names[len(c.names)-1], c.names[0]
		}
		if object == "" || strings.Trim(object, "0") == "" {
			object = c.header[0] + ":" + name
		}
		date := c.header[2]
		if len(date) >= 16 {
			date = strings.Replace(date[:16], "T", " ", 1)
		}
		v := &Version{Short: c.header[1], Date: date, Author: c.header[3], Subject: c.header[4]}
		v.Err = v.load(blobs, object, name, keys, cache)
		if older != "" {
			name = older // what older commits call it
		}
		// A key failure (wrong PIN, cancelled prompt, YubiKey removed) would repeat for every
		// older commit, each time asking again or replaying a wrong PIN; stop instead.
		var ke *keyError
		if errors.As(v.Err, &ke) {
			return nil, v.Err
		}
		versions = append(versions, v)
	}
	return versions, nil
}

// isCommitLine reports whether a token of the log is a commit's line: a full hash (SHA-1 or
// SHA-256), then the field separator.
func isCommitLine(t string) bool {
	i := strings.IndexByte(t, '\x1f')
	if i != 40 && i != 64 {
		return false
	}
	for _, c := range t[:i] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// load reads and decrypts the file at object (a blob, or rev:path), keeping only verified
// versions.
func (v *Version) load(blobs *blobReader, object, name string, keys Keys, cache *KeyCache) error {
	text, err := blobs.read(object)
	if err != nil {
		return err
	}
	d, err := Decrypt(text, name, keys, cache)
	if err != nil {
		return err
	}
	v.Fields, v.Paths = map[string]string{}, map[string]string{}
	for _, f := range d.Fields {
		v.Fields[f.ID] = f.Value
		v.Paths[f.ID] = f.Path
		v.IDs = append(v.IDs, f.ID)
	}
	return nil
}

// PreviousValues lists earlier values of the field with id, newest first, skipping the run
// of the current value. Each is dated by the oldest consecutive commit that had it, i.e.
// when it was set. Versions that couldn't be read or verified are skipped.
func PreviousValues(versions []*Version, id, current string) []Previous {
	var out []Previous
	last := current
	for i := 0; i < len(versions); {
		value, ok := versions[i].value(id)
		if !ok {
			i++
			continue
		}
		oldest := i
		for oldest+1 < len(versions) {
			next, ok := versions[oldest+1].value(id)
			if !ok || next != value {
				break
			}
			oldest++
		}
		if value != last {
			out = append(out, Previous{Value: value, Version: versions[oldest]})
			last = value
		}
		i = oldest + 1
	}
	return out
}

// RemovedFields lists fields present in history but missing from current, in the order
// they last appeared. A removal is only credited to a verified commit.
func RemovedFields(versions []*Version, current []Field) []Removed {
	have := map[string]bool{}
	for _, f := range current {
		have[f.ID] = true
	}
	var out []Removed
	for i, v := range versions {
		if v.Err != nil {
			continue
		}
		for _, id := range v.IDs {
			if have[id] {
				continue
			}
			have[id] = true
			r := Removed{ID: id, Path: v.Paths[id], Value: v.Fields[id], Earlier: PreviousValues(versions[i:], id, v.Fields[id])}
			// The newer commit right after the last one that had it removed it, if that
			// commit could be verified; with none newer it was removed in the working copy.
			switch {
			case i == 0:
				r.SinceLastCommit = true
			case versions[i-1].Err == nil:
				r.RemovedIn = versions[i-1]
			}
			out = append(out, r)
		}
	}
	return out
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("%s", msg)
		}
		return "", err
	}
	return string(out), nil
}

// blobReader reads git objects through one `git cat-file --batch-command` process: each
// object's size is asked for first, so an oversized one is never sent.
type blobReader struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
}

func newBlobReader(ctx context.Context, root string) (*blobReader, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "--batch-command")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &blobReader{cmd, in, bufio.NewReader(out)}, nil
}

// ask sends a command for object and returns the object's size from the answer
// "<oid> <type> <size>" (anything else, such as "<object> missing", is an error).
func (b *blobReader) ask(command, object string) (int, error) {
	if _, err := io.WriteString(b.in, command+" "+object+"\n"); err != nil {
		return 0, err
	}
	header, err := b.out.ReadString('\n')
	if err != nil {
		return 0, err
	}
	f := strings.Fields(header)
	if len(f) != 3 {
		return 0, fmt.Errorf("git: %s", strings.TrimSpace(header))
	}
	size, err := strconv.Atoi(f[2])
	if err != nil {
		return 0, fmt.Errorf("git: %s", strings.TrimSpace(header))
	}
	return size, nil
}

// read returns an object's content, refusing ones larger than maxFileSize.
func (b *blobReader) read(object string) ([]byte, error) {
	if strings.ContainsAny(object, "\n\r") { // the protocol is line-based
		return nil, errors.New("unsupported file name")
	}
	size, err := b.ask("info", object)
	if err != nil {
		return nil, err
	}
	if size > maxFileSize {
		return nil, fmt.Errorf("larger than %s", sizeText(maxFileSize))
	}
	if size, err = b.ask("contents", object); err != nil {
		return nil, err
	}
	data := make([]byte, size+1) // content and a newline
	if _, err := io.ReadFull(b.out, data); err != nil {
		return nil, err
	}
	return data[:size], nil
}

func (b *blobReader) close() {
	b.in.Close()
	b.cmd.Wait()
}
