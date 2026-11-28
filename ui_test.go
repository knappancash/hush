package main

import (
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

// harness drives the real UI layout with synthetic pointer events through Gio's input
// router, so clicks go through the same hit testing as in the window.
type harness struct {
	t      *testing.T
	u      *UI
	router input.Router
	ops    op.Ops
}

func (h *harness) frame() {
	h.u.drain()
	h.ops.Reset()
	gtx := layout.Context{
		Ops:         &h.ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1280, 820)),
		Source:      h.router.Source(),
		Now:         time.Now(),
	}
	h.u.layout(gtx)
	h.router.Frame(&h.ops)
}

func (h *harness) click(x, y float32, buttons pointer.Buttons) {
	pos := f32.Pt(x, y)
	h.router.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pos},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: buttons, Position: pos},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pos},
	)
	h.frame()
	h.frame()
}

// waitLoaded runs posted results until no item is still decrypting.
func (h *harness) waitLoaded() {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.u.drain()
		busy := false
		for _, it := range h.u.s.Items {
			busy = busy || it.State == Loading || it.History == HistoryLoading
		}
		if !busy {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("timed out waiting for decryption")
}

// Left-click on a list row opens it, right-click opens the file menu, clicking a masked
// value reveals it, and Conceal all hides it again.
func TestClicks(t *testing.T) {
	need(t, "sops")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	id, keyFile := newKey(t, dir)
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	secrets := filepath.Join(dir, "secrets")
	os.MkdirAll(secrets, 0o700)
	os.WriteFile(filepath.Join(secrets, "plain.yaml"), []byte("db:\n  password: hunter2\n"), 0o600)
	enc := run(t, secrets, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml")
	os.Remove(filepath.Join(secrets, "plain.yaml"))
	os.WriteFile(filepath.Join(secrets, "app.yaml"), enc, 0o600)

	h := &harness{t: t}
	h.u = newUI(func() {}, []string{dir})
	if len(h.u.s.Items) != 1 {
		t.Fatalf("found %d items", len(h.u.s.Items))
	}
	h.u.s.Unlock()
	h.waitLoaded()
	h.frame()

	// First row of the item list: sidebar (232) + border, list inset; below search and header.
	rowX, rowY := float32(232+1+60), float32(12+40+12+20+6+28)
	h.click(rowX, rowY, pointer.ButtonPrimary)
	if h.u.selected != h.u.s.Items[0] {
		t.Fatal("left-click on a row didn't open the item")
	}
	h.waitLoaded()
	h.frame()

	h.click(rowX, rowY, pointer.ButtonSecondary)
	if h.u.menu == nil || h.u.menu.item != h.u.s.Items[0] {
		t.Fatal("right-click didn't open the file menu")
	}
	h.click(5, 5, pointer.ButtonPrimary) // outside closes it
	if h.u.menu != nil {
		t.Fatal("click outside didn't close the menu")
	}

	it := h.u.s.Items[0]
	key := it.Path + "\x00db.password"
	if h.u.shown(it, key) {
		t.Fatal("value visible before reveal")
	}
	// The masked value sits in the detail column, below the header (56) and the section title.
	maskX, maskY := float32(232+1+340+1+28+30), float32(22+56+18+18+10+16+20)
	h.click(maskX, maskY, pointer.ButtonPrimary)
	if !h.u.shown(it, key) {
		t.Fatal("clicking the masked value didn't reveal it")
	}
	h.u.setRevealAll(it, false)
	if h.u.shown(it, key) || h.u.anyRevealed(it) {
		t.Fatal("Conceal all left the value visible")
	}
}
