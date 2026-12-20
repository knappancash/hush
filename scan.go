// Finding the sops files under the chosen folders.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// scan returns the sops files under roots, and the folders or sops files it couldn't read.
// With several roots, names start with the root's own name to tell them apart; a file
// reachable from two roots is listed once.
func scan(roots []string) ([]*Item, []string) {
	var items []*Item
	var problems []string
	seen, visited := map[string]bool{}, map[string]bool{}
	names := rootNames(roots)
	for i, root := range roots {
		var found []string
		findSopsFiles(root, &found, &problems, visited)
		// Files of a folder first, then its subfolders.
		sort.Slice(found, func(a, b int) bool {
			da, db := filepath.Dir(found[a]), filepath.Dir(found[b])
			if da != db {
				return da < db
			}
			return found[a] < found[b]
		})
		prefix := ""
		if len(roots) > 1 {
			prefix = names[i] + "/"
		}
		for _, p := range found {
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				real = p
			}
			if seen[real] { // nested or repeated folders
				continue
			}
			seen[real] = true
			o, err := ReadOutline(p)
			if errors.Is(err, errNotSops) {
				continue
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", Tilde(p), unwrapPathError(err)))
				continue
			}
			rel, _ := filepath.Rel(root, p)
			items = append(items, &Item{Path: p, Name: prefix + rel, Outline: o})
		}
	}
	return items, problems
}

// stamp is what tells a file changed: its modification time and size.
type stamp struct {
	mod, size int64
}

// stamps finds the files under roots that scan would look at, with their stamps, to notice
// files that were changed, added or removed without reading them.
func stamps(roots []string) map[string]stamp {
	var found, problems []string
	visited := map[string]bool{}
	for _, root := range roots {
		findSopsFiles(root, &found, &problems, visited)
	}
	out := make(map[string]stamp, len(found))
	for _, p := range found {
		if fi, err := os.Stat(p); err == nil {
			out[p] = stamp{fi.ModTime().UnixNano(), fi.Size()}
		}
	}
	return out
}

// rootNames names the scanned folders for item names: their own names, with as many parent
// folders as it takes to tell apart folders of the same name (work/secrets, home/secrets).
func rootNames(roots []string) []string {
	names := make([]string, len(roots))
	for depth := 1; ; depth++ {
		count := map[string]int{}
		for i, r := range roots {
			parts := strings.Split(filepath.Clean(r), string(filepath.Separator))
			names[i] = filepath.Join(parts[max(0, len(parts)-depth):]...)
			count[names[i]]++
		}
		unique := true
		for _, n := range count {
			unique = unique && n == 1
		}
		if unique || depth > 64 {
			return names
		}
	}
}

// findSopsFiles collects the files under dir with a sops extension, following symbolic
// links (visited stops loops of linked folders).
func findSopsFiles(dir string, out, problems *[]string, visited map[string]bool) {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		if visited[real] {
			return
		}
		visited[real] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		*problems = append(*problems, fmt.Sprintf("%s: %v", Tilde(dir), unwrapPathError(err)))
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(dir, name)
		mode := e.Type()
		if mode&os.ModeSymlink != 0 {
			fi, err := os.Stat(p)
			if err != nil {
				continue // dangling link
			}
			mode = fi.Mode().Type()
		}
		if mode.IsDir() {
			if !strings.HasPrefix(name, ".") && name != "node_modules" && name != "target" {
				findSopsFiles(p, out, problems, visited)
			}
			continue
		}
		switch filepath.Ext(name) {
		case ".yaml", ".yml", ".json", ".env", ".ini":
		default:
			continue
		}
		if mode.IsRegular() {
			*out = append(*out, p)
		}
	}
}

// unwrapPathError drops the path from an *os.PathError (the caller already shows it).
func unwrapPathError(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
