// Item: one sops file as the session and the GUI see it.
package main

import (
	"path/filepath"
	"strings"
)

type HistoryState int

const (
	HistoryNone HistoryState = iota
	HistoryLoading
	HistoryLoaded
	HistoryFailed
)

// Item is one sops file.
type Item struct {
	Path string
	// Name relative to its folder (prefixed with the folder's name when there are several).
	Name    string
	Outline *Outline

	State     State
	Decrypted *Decrypted
	Err       string
	// ViaYubiKey: the current or last decryption attempt used the YubiKey.
	ViaYubiKey bool
	// yubiKeyRetry: the last attempt failed in the YubiKey itself (wrong PIN, cancelled,
	// unplugged), so it's worth trying again.
	yubiKeyRetry bool

	HistoryState HistoryState
	History      *History
	HistoryErr   string

	// rev counts reloads, so results of work started before one are dropped.
	rev int
	// search: searchText for the outline searchOf.
	search   string
	searchOf *Outline
}

// searchText is the item's name and field paths in lower case, one per line, for the search
// (worked out once per outline, not on every frame).
func (it *Item) searchText() string {
	if it.searchOf != it.Outline {
		var b strings.Builder
		b.WriteString(strings.ToLower(it.Name))
		for _, f := range it.Outline.Fields {
			b.WriteByte('\n')
			b.WriteString(strings.ToLower(f.Path))
		}
		it.search, it.searchOf = b.String(), it.Outline
	}
	return it.search
}

// Folder is the item's folder part, e.g. "secrets/apps".
func (it *Item) Folder() string {
	if i := strings.LastIndex(it.Name, "/"); i >= 0 {
		return it.Name[:i]
	}
	return ""
}

// Title is the file name without extension.
func (it *Item) Title() string {
	base := filepath.Base(it.Name)
	return strings.TrimSuffix(base, filepath.Ext(base))
}
