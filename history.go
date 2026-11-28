package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxCommits bounds how many commits are read per file.
const maxCommits = "200"

// Version is a committed version of a sops file.
type Version struct {
	Short   string
	Date    string // author date, "YYYY-MM-DD HH:MM"
	Author  string
	Subject string
	// Fields by path, or Err if this version couldn't be decrypted.
	Fields map[string]string
	Paths  []string // field paths in document order
	Err    error
}

func (v *Version) value(path string) (string, bool) {
	if v.Err != nil {
		return "", false
	}
	val, ok := v.Fields[path]
	return val, ok
}

// Previous is a value a field had before, with the oldest commit that set it.
type Previous struct {
	Value   string
	Version *Version
}

// Removed is a field present in some commit but not in the current file.
type Removed struct {
	Path string
	// Value it had in the newest commit that still contained it.
	Value string
	// RemovedIn is the commit that dropped it; nil if it was removed after the last commit.
	RemovedIn *Version
	// Earlier values, before Value.
	Earlier []Previous
}

// LoadHistory returns the committed versions of path, newest first, following renames.
// Each is decrypted with sops; the shared cache means they usually reuse the data key.
func LoadHistory(path string, keys Keys, cache *KeyCache) ([]*Version, error) {
	root, err := git(filepath.Dir(path), "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("Not in a git repository")
	}
	root = strings.TrimSpace(root)
	abs, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(realRoot, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("file is outside its git repository")
	}

	log, err := git(root, "log", "--follow", "-n", maxCommits,
		"--format=%x1e%H%x1f%h%x1f%aI%x1f%an%x1f%s", "--name-only", "--", rel)
	if err != nil {
		return nil, err
	}
	var versions []*Version
	for _, record := range strings.Split(log, "\x1e") {
		if strings.TrimSpace(record) == "" {
			continue
		}
		lines := strings.Split(record, "\n")
		header := strings.Split(lines[0], "\x1f")
		if len(header) != 5 {
			continue
		}
		// With --follow, the file's name in that commit (it may have been renamed since).
		name := rel
		for _, l := range lines[1:] {
			if strings.TrimSpace(l) != "" {
				name = strings.TrimSpace(l)
				break
			}
		}
		date := header[2]
		if len(date) >= 16 {
			date = strings.Replace(date[:16], "T", " ", 1)
		}
		v := &Version{Short: header[1], Date: date, Author: header[3], Subject: header[4]}
		text, err := git(root, "show", header[0]+":"+name)
		if err == nil {
			var d *Decrypted
			d, err = Decrypt([]byte(text), name, keys, cache)
			if err == nil {
				v.Fields = map[string]string{}
				for _, f := range d.Fields {
					v.Fields[f.Path] = f.Value
					v.Paths = append(v.Paths, f.Path)
				}
			}
		}
		v.Err = err
		versions = append(versions, v)
	}
	return versions, nil
}

// PreviousValues lists earlier values of the field at path, newest first, skipping the run
// of the current value. Each is dated by the oldest consecutive commit that had it, i.e.
// when it was set.
func PreviousValues(versions []*Version, path, current string) []Previous {
	var out []Previous
	last := current
	for i := 0; i < len(versions); {
		value, ok := versions[i].value(path)
		if !ok {
			i++
			continue
		}
		oldest := i
		for oldest+1 < len(versions) {
			next, ok := versions[oldest+1].value(path)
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
// they last appeared.
func RemovedFields(versions []*Version, current []Field) []Removed {
	have := map[string]bool{}
	for _, f := range current {
		have[f.Path] = true
	}
	var out []Removed
	for i, v := range versions {
		if v.Err != nil {
			continue
		}
		for _, path := range v.Paths {
			if have[path] {
				continue
			}
			have[path] = true
			r := Removed{Path: path, Value: v.Fields[path], Earlier: PreviousValues(versions[i:], path, v.Fields[path])}
			if i > 0 {
				r.RemovedIn = versions[i-1]
			}
			out = append(out, r)
		}
	}
	return out
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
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
