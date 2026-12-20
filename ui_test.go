package main

import (
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gioui.org/io/transfer"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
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
	// drawn is true when the last frame drew a modal dialog.
	drawn bool
}

func (h *harness) frame() { h.frameWith(nil) }

// frameWith lays out one frame; before is run first with the frame's context.
func (h *harness) frameWith(before func(gtx C)) {
	h.u.drain()
	h.ops.Reset()
	gtx := layout.Context{
		Ops:         &h.ops,
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(1280, 820)),
		Source:      h.router.Source(),
		Now:         time.Now(),
	}
	if before != nil {
		before(gtx)
	}
	h.u.layout(gtx)
	h.drawn = h.u.modalDrawn
	h.router.Frame(&h.ops)
}

func (h *harness) click(x, y float32, buttons pointer.Buttons) {
	pos := f32.Pt(x, y)
	h.router.Queue(
		pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pos},
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: buttons, Position: pos},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: pos},
	)
	// One frame, like the window: a click must take effect in the frame that handles it.
	h.frame()
}

// waitScanned runs posted results until the folder scan finished.
func (h *harness) waitScanned() {
	deadline := time.Now().Add(10 * time.Second)
	for h.u.s.Scanning {
		if time.Now().After(deadline) {
			h.t.Fatal("timed out waiting for the scan")
		}
		time.Sleep(10 * time.Millisecond)
		h.u.drain()
	}
}

// waitLoaded runs posted results until no item is still decrypting.
func (h *harness) waitLoaded() {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		h.u.drain()
		busy := h.u.s.Unlocking
		for _, it := range h.u.s.Items {
			busy = busy || it.State == Loading || it.HistoryState == HistoryLoading
		}
		if !busy {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatal("timed out waiting for decryption")
}

// newSopsHarness runs the UI on a folder (not in git) with one sops file, app.yaml, made from
// plain, and an age key file for it as the default.
func newSopsHarness(t *testing.T, plain string) (*harness, string) {
	need(t, "sops")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	id, keyFile := newKey(t, dir)
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	secrets := filepath.Join(dir, "secrets")
	os.MkdirAll(secrets, 0o700)
	os.WriteFile(filepath.Join(secrets, "plain.yaml"), []byte(plain), 0o600)
	enc := run(t, secrets, keyFile, "sops", "encrypt", "--age", id.Recipient().String(), "plain.yaml")
	os.Remove(filepath.Join(secrets, "plain.yaml"))
	path := filepath.Join(secrets, "app.yaml")
	os.WriteFile(path, enc, 0o600)

	h := &harness{t: t}
	h.u = newUI(func() {}, []string{dir})
	h.waitScanned()
	if len(h.u.s.Items) != 1 {
		t.Fatalf("found %d items", len(h.u.s.Items))
	}
	return h, keyFile
}

// Left-click on a list row opens it, right-click opens the file menu, clicking a masked
// value reveals it, and Conceal all hides it again.
func TestClicks(t *testing.T) {
	h, _ := newSopsHarness(t, "db:\n  password: hunter2\n")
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
	h.frame() // the redraw closing it asks for, with the content behind it active again

	it := h.u.s.Items[0]
	key := it.Path + "\x00" + `["db","password"]`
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

// Typing a PIN and pressing Enter submits the dialog, both over the lock screen (where Enter
// also means "Unlock") and over the vault.
func TestPromptEnterSubmits(t *testing.T) {
	for _, unlocked := range []bool{false, true} {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		h := &harness{t: t}
		h.u = newUI(func() {}, []string{t.TempDir()})
		if unlocked {
			h.u.s.Browse()
		}
		p := &prompt{kind: promptSecret, msg: "Enter PIN for YubiKey with serial 1"}
		p.setup()
		h.u.prompt = p
		h.frame()
		h.frame()
		h.router.Queue(key.EditEvent{Text: "1234"},
			key.Event{Name: key.NameReturn, State: key.Press}, key.Event{Name: key.NameReturn, State: key.Release})
		h.frame()
		h.frame()
		select {
		case a := <-p.reply:
			if !a.ok || a.value != "1234" {
				t.Fatalf("unlocked=%v: got %+v", unlocked, a)
			}
		default:
			t.Fatalf("unlocked=%v: Enter didn't submit the PIN", unlocked)
		}
		if h.u.prompt != nil {
			t.Fatalf("unlocked=%v: dialog still open", unlocked)
		}
	}
}

// Clicking the backdrop closes Settings; clicking the dialog's own empty space doesn't.
func TestSettingsCloseOnOutsideClick(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	h := &harness{t: t}
	h.u = newUI(func() {}, []string{t.TempDir()})
	h.frameWith(func(gtx C) { h.u.openSettings(gtx, h.u.btn("side.settings")) })
	h.frame()
	// The 560dp dialog is centered in the 1280×820 window: x 360…920. Its left padding is
	// empty card space.
	h.click(372, 410, pointer.ButtonPrimary)
	if !h.u.settingsOpen {
		t.Fatal("a click inside the dialog closed it")
	}
	h.click(100, 410, pointer.ButtonPrimary)
	if h.u.settingsOpen {
		t.Fatal("a click outside didn't close Settings")
	}
	// The frame that handled the click must not draw the dialog anymore, or it lingers on
	// screen until the next input.
	h.u.settingsOpen = true
	h.frame()
	h.click(100, 410, pointer.ButtonPrimary)
	if h.drawn {
		t.Fatal("Settings was still drawn in the frame that closed it")
	}
}

func newHarness(t *testing.T) *harness {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	h := &harness{t: t}
	h.u = newUI(func() {}, []string{t.TempDir()})
	h.waitScanned()
	return h
}

// A copied secret is removed from the clipboard after clipboardTTL, but only if the
// clipboard still holds it.
func TestClipboardClearsCopiedSecret(t *testing.T) {
	for _, changed := range []bool{false, true} {
		h := newHarness(t)
		start := time.Now()
		h.u.now = func() time.Time { return start }
		h.frameWith(func(gtx C) { h.u.copySecret(gtx, "s3cret") })
		if _, data, _ := h.router.WriteClipboard(); string(data) != "s3cret" {
			t.Fatalf("clipboard = %q after copy", data)
		}
		h.u.now = func() time.Time { return start.Add(clipboardTTL + time.Second) }
		h.frame()
		if !h.router.ClipboardRequested() {
			t.Fatal("clipboard wasn't read after the timeout")
		}
		current := "s3cret"
		if changed {
			current = "something else"
		}
		h.router.Queue(transfer.DataEvent{Type: "application/text", Open: func() io.ReadCloser {
			return io.NopCloser(strings.NewReader(current))
		}})
		h.frame()
		_, data, ok := h.router.WriteClipboard()
		switch {
		case !changed && (!ok || len(data) != 0):
			t.Fatalf("secret still on the clipboard: %q", data)
		case changed && ok:
			t.Fatalf("overwrote a newer clipboard: %q", data)
		}
		if h.u.clip != nil {
			t.Fatal("clipboard state not reset")
		}
	}
}

// The vault locks itself after idleLock without input, and not before; it can be disabled.
func TestIdleLock(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		h := newHarness(t)
		h.u.cfg.DisableAutoLock = disabled
		h.u.s.Browse()
		start := time.Now()
		h.u.now = func() time.Time { return start }
		h.u.lastActivity = start
		h.frame()
		h.u.now = func() time.Time { return start.Add(idleLock - time.Second) }
		h.frame()
		if !h.u.s.Unlocked {
			t.Fatal("locked too early")
		}
		h.u.now = func() time.Time { return start.Add(idleLock + time.Second) }
		h.frame()
		if h.u.s.Unlocked == !disabled {
			t.Fatalf("disabled=%v: unlocked=%v after the idle timeout", disabled, h.u.s.Unlocked)
		}
	}
}

// Arrow keys move through the list; Ctrl+F focuses the search, and arrows then stay with it.
func TestKeyboardNavigation(t *testing.T) {
	h := newHarness(t)
	h.u.s.Items = []*Item{
		{Path: "/a.yaml", Name: "a.yaml", Outline: &Outline{}},
		{Path: "/b.yaml", Name: "b.yaml", Outline: &Outline{}},
	}
	h.u.s.Browse()
	h.frame()
	press := func(name key.Name, mods key.Modifiers) {
		h.router.Queue(key.Event{Name: name, Modifiers: mods, State: key.Press})
		h.frame()
		h.frame()
	}
	press(key.NameDownArrow, 0)
	if h.u.selected != h.u.s.Items[0] {
		t.Fatal("Down didn't select the first item")
	}
	press(key.NameDownArrow, 0)
	press(key.NameDownArrow, 0)
	if h.u.selected != h.u.s.Items[1] {
		t.Fatal("Down didn't move to (and stop at) the last item")
	}
	press(key.NameUpArrow, 0)
	if h.u.selected != h.u.s.Items[0] {
		t.Fatal("Up didn't move back")
	}
	press("F", key.ModShortcut)
	if !h.router.Source().Focused(&h.u.search) {
		t.Fatal("Ctrl+F didn't focus the search")
	}
	press(key.NameDownArrow, 0)
	if h.u.selected != h.u.s.Items[0] {
		t.Fatal("arrows moved the selection while typing in the search")
	}
	// The window turns an unhandled Tab into MoveFocus; do the same here.
	h.router.MoveFocus(key.FocusForward)
	h.frame()
	focused := false
	for _, c := range h.u.clicks {
		focused = focused || h.router.Source().Focused(c)
	}
	if !focused {
		t.Fatal("Tab didn't move focus to a button")
	}
	press("L", key.ModShortcut)
	if h.u.s.Unlocked {
		t.Fatal("Ctrl+L didn't lock")
	}
}

// Menus open at the pointer and flip to stay inside the window.
func TestMenuPosition(t *testing.T) {
	win, size := image.Pt(1000, 800), image.Pt(220, 180)
	cases := []struct{ at, want image.Point }{
		{image.Pt(100, 100), image.Pt(100, 100)},
		{image.Pt(950, 100), image.Pt(730, 100)},
		{image.Pt(100, 750), image.Pt(100, 570)},
		{image.Pt(990, 790), image.Pt(770, 610)},
	}
	for _, c := range cases {
		if got := menuPosition(c.at, size, win, 8); got != c.want {
			t.Errorf("menuPosition(%v) = %v, want %v", c.at, got, c.want)
		}
	}
}

// Ctrl+C on a selected value goes through clipboard clearing; in the PIN dialog it copies
// nothing.
func TestCopyShortcut(t *testing.T) {
	h := newHarness(t)
	h.u.s.Items = []*Item{{Path: "/a.yaml", Name: "a.yaml", Outline: &Outline{}, State: Loaded,
		Decrypted: &Decrypted{Fields: []Field{{ID: "token", Path: "token", Value: "s3cret", Encrypted: true}}}}}
	h.u.s.Unlocked = true
	it := h.u.s.Items[0]
	h.u.selected = it
	fk := it.Path + "\x00token"
	h.u.reveal[fk] = true
	h.frame()
	sel := h.u.sel[fk]
	if sel == nil {
		t.Fatal("revealed value has no selection state")
	}
	sel.SetCaret(0, len("s3cret"))
	h.frameWith(func(gtx C) { gtx.Execute(key2FocusCmd(sel)) })
	h.frame()
	h.router.Queue(keyEvent("C"))
	h.frame()
	if _, data, _ := h.router.WriteClipboard(); string(data) != "s3cret" || h.u.clip == nil {
		t.Fatalf("Ctrl+C on a value: clipboard %q, clearing scheduled %v", data, h.u.clip != nil)
	}

	p := &prompt{kind: promptSecret, msg: "PIN"}
	p.setup()
	h.u.prompt = p
	h.frame()
	h.frame()
	h.router.Queue(key.EditEvent{Text: "123456"})
	h.frame()
	p.ed.SetCaret(0, 6)
	h.router.Queue(keyEvent("C"))
	h.frame()
	if _, data, ok := h.router.WriteClipboard(); ok {
		t.Fatalf("Ctrl+C in the PIN dialog copied %q", data)
	}
}

// In the search field, Ctrl+Backspace and Ctrl+Delete delete a word, and Up and Down go to
// the start and end.
func TestSearchFieldKeys(t *testing.T) {
	h := newHarness(t)
	h.u.s.Browse()
	h.frame()
	press := func(name key.Name, mods key.Modifiers) {
		h.router.Queue(key.Event{Name: name, Modifiers: mods, State: key.Press})
		h.frame()
	}
	press("F", key.ModShortcut)
	h.u.search.SetText("db/pass word")
	h.u.search.SetCaret(12, 12)
	press(key.NameDeleteBackward, key.ModShortcut)
	if got := h.u.search.Text(); got != "db/pass " {
		t.Fatalf("Ctrl+Backspace left %q", got)
	}
	press(key.NameUpArrow, 0)
	if c, a := h.u.search.Selection(); c != 0 || a != 0 {
		t.Fatalf("Up: caret %d, anchor %d", c, a)
	}
	press(key.NameDeleteForward, key.ModShortcut)
	if got := h.u.search.Text(); got != "/pass " {
		t.Fatalf("Ctrl+Delete left %q", got)
	}
	press(key.NameDownArrow, key.ModShift)
	if c, a := h.u.search.Selection(); c != 6 || a != 0 {
		t.Fatalf("Shift+Down: caret %d, anchor %d", c, a)
	}
	if h.u.filter != "/pass " {
		t.Fatalf("filter %q not updated", h.u.filter)
	}
}

func keyEvent(name key.Name) key.Event {
	return key.Event{Name: name, Modifiers: key.ModShortcut, State: key.Press}
}

func key2FocusCmd(tag any) key.FocusCmd { return key.FocusCmd{Tag: tag} }

// Failing to load history (here: not in git) shows the error and doesn't start again on the
// next frame (which used to run git on every frame).
func TestHistoryFailureNotRetriedEveryFrame(t *testing.T) {
	h, _ := newSopsHarness(t, "a: b\n")
	h.u.s.Unlock()
	h.waitLoaded()
	h.u.selected = h.u.s.Items[0]
	h.frame()
	h.waitLoaded()
	it := h.u.s.Items[0]
	if it.HistoryState != HistoryFailed || it.HistoryErr != errNoRepo.Error() {
		t.Fatalf("history %v %q", it.HistoryState, it.HistoryErr)
	}
	h.frame()
	if it.HistoryState != HistoryFailed {
		t.Fatalf("history loaded again on the next frame (state %v)", it.HistoryState)
	}
}

// If the clipboard doesn't answer the check, the secret is cleared anyway after a moment.
func TestClipboardClearedWhenUnreadable(t *testing.T) {
	h := newHarness(t)
	start := time.Now()
	h.u.now = func() time.Time { return start }
	h.frameWith(func(gtx C) { h.u.copySecret(gtx, "s3cret") })
	h.router.WriteClipboard()
	h.u.now = func() time.Time { return start.Add(clipboardTTL + time.Second) }
	h.frame()
	if !h.router.ClipboardRequested() {
		t.Fatal("clipboard wasn't read after the timeout")
	}
	h.u.now = func() time.Time { return start.Add(clipboardTTL + time.Second + clipReadTimeout) }
	h.frame()
	if _, data, ok := h.router.WriteClipboard(); !ok || len(data) != 0 {
		t.Fatalf("secret left on an unreadable clipboard: ok=%v %q", ok, data)
	}
	if h.u.clip != nil {
		t.Fatal("clipboard state not reset")
	}
}

// Unlocking counts as activity: a lock screen left open longer than idleLock doesn't lock
// again right after unlocking without touching the mouse.
func TestUnlockResetsIdleTimer(t *testing.T) {
	h := newHarness(t)
	start := time.Now()
	h.u.now = func() time.Time { return start }
	h.frame()
	h.u.now = func() time.Time { return start.Add(2 * idleLock) }
	h.u.s.Browse()
	h.frame()
	h.frame()
	if !h.u.s.Unlocked {
		t.Fatal("locked right after unlocking")
	}
}

// Reload from disk picks up a file changed outside the app (e.g. with sops edit), and the new
// values start hidden even if the old ones were revealed.
func TestReload(t *testing.T) {
	for _, all := range []bool{false, true} {
		h, keyFile := newSopsHarness(t, "a: old\n")
		h.u.s.Unlock()
		h.waitLoaded()
		it := h.u.s.Items[0]
		key := it.Path + "\x00" + it.Decrypted.Fields[0].ID
		if all {
			h.u.setRevealAll(it, true)
		} else {
			h.u.reveal[key] = true
		}
		run(t, filepath.Dir(it.Path), keyFile, "sops", "set", it.Path, `["a"]`, `"new"`)
		h.u.reload(it)
		for deadline := time.Now().Add(10 * time.Second); h.u.toast == "" && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			h.u.drain()
		}
		h.waitLoaded()
		if h.u.toast != "Reloaded" || it.State != Loaded || it.Decrypted.Fields[0].Value != "new" {
			t.Fatalf("after reload: %q state %v %+v", h.u.toast, it.State, it.Decrypted)
		}
		if h.u.shown(it, key) {
			t.Fatalf("reveal all=%v: the new value is shown without revealing it", all)
		}
	}
}

// Opened from the keyboard, the file menu takes focus (its first action) and gives it back
// to its button when closed; the content behind it can't be reached meanwhile.
func TestMenuKeyboardFocus(t *testing.T) {
	h := newHarness(t)
	h.u.s.Items = []*Item{{Path: "/a.yaml", Name: "a.yaml", Outline: &Outline{}}}
	h.u.s.Browse()
	h.u.selected = h.u.s.Items[0]
	h.frame()
	more := h.u.btn("detail.more")
	// A pointer click opens it at the pointer, without taking the focus into it.
	h.click(1232, 39, pointer.ButtonPrimary)
	if h.u.menu == nil || h.u.menu.from != nil {
		t.Fatal("clicking the more button didn't open the menu as a pointer menu")
	}
	h.router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	h.frame()
	h.frame()
	// Right after that, the keyboard still counts as the keyboard.
	h.frameWith(func(gtx C) { gtx.Execute(key.FocusCmd{Tag: more}) })
	h.frame()
	h.router.Queue(key.Event{Name: key.NameReturn, State: key.Press}, key.Event{Name: key.NameReturn, State: key.Release})
	h.frame()
	h.frame()
	if h.u.menu == nil || h.u.menu.from != more {
		t.Fatal("Enter on the more button didn't open the menu from the keyboard")
	}
	if !h.router.Source().Focused(h.u.btn("menu:0")) {
		t.Fatal("the menu's first action isn't focused")
	}
	h.router.MoveFocus(key.FocusForward)
	h.frame()
	if !h.router.Source().Focused(h.u.btn("menu:1")) {
		t.Fatal("Tab left the menu")
	}
	arrow := func(name key.Name) {
		h.router.Queue(key.Event{Name: name, State: key.Press})
		h.frame()
		h.frame()
	}
	arrow(key.NameDownArrow)
	if !h.router.Source().Focused(h.u.btn("menu:2")) {
		t.Fatal("Down didn't move to the next action")
	}
	arrow(key.NameUpArrow)
	arrow(key.NameUpArrow)
	arrow(key.NameUpArrow)
	last := fmt.Sprintf("menu:%d", h.u.menu.actions-1)
	if !h.router.Source().Focused(h.u.btn(last)) || h.u.selected != h.u.s.Items[0] {
		t.Fatal("Up didn't wrap around to the last action (or moved the list selection)")
	}
	h.router.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	h.frame()
	h.frame()
	if h.u.menu != nil || !h.router.Source().Focused(more) {
		t.Fatal("Esc didn't close the menu and refocus its button")
	}
}

// A late clipboard answer for an earlier copy doesn't count for a newer one.
func TestClipboardStaleAnswer(t *testing.T) {
	h := newHarness(t)
	start := time.Now()
	h.u.now = func() time.Time { return start }
	h.frameWith(func(gtx C) { h.u.copySecret(gtx, "first") })
	h.u.now = func() time.Time { return start.Add(clipboardTTL + time.Second) }
	h.frame() // asks the clipboard for the first copy
	h.frameWith(func(gtx C) { h.u.copySecret(gtx, "second") })
	second := h.u.clip
	h.router.Queue(transfer.DataEvent{Type: "application/text", Open: func() io.ReadCloser {
		return io.NopCloser(strings.NewReader("something else"))
	}})
	h.frame()
	if h.u.clip != second {
		t.Fatal("the answer for the first copy dropped the second one's clearing")
	}
}

// On the lock screen, Enter activates a focused button instead of the default Unlock.
func TestEnterActivatesFocusedButton(t *testing.T) {
	h, _ := newSopsHarness(t, "a: b\n")
	h.frame()
	h.frameWith(func(gtx C) { gtx.Execute(key.FocusCmd{Tag: h.u.btn("lock.browse")}) })
	h.frame()
	h.router.Queue(key.Event{Name: key.NameReturn, State: key.Press}, key.Event{Name: key.NameReturn, State: key.Release})
	h.frame()
	h.frame()
	if !h.u.s.Browsing {
		t.Fatalf("Enter on the focused link didn't browse (unlocked=%v unlocking=%v)", h.u.s.Unlocked, h.u.s.Unlocking)
	}
}

// Moving focus with Tab or scrolling counts as activity for the idle lock.
func TestIdleLockSeesFocusAndScroll(t *testing.T) {
	for _, scroll := range []bool{false, true} {
		h := newHarness(t)
		for i := range 60 {
			h.u.s.Items = append(h.u.s.Items, &Item{Path: fmt.Sprintf("/%02d.yaml", i), Name: fmt.Sprintf("%02d.yaml", i), Outline: &Outline{}})
		}
		h.u.s.Browse()
		start := time.Now()
		h.u.now = func() time.Time { return start }
		h.frame()
		h.u.now = func() time.Time { return start.Add(idleLock - time.Second) }
		if scroll {
			h.router.Queue(pointer.Event{Kind: pointer.Scroll, Source: pointer.Mouse, Position: f32.Pt(400, 400), Scroll: f32.Pt(0, 200)})
		} else {
			h.router.MoveFocus(key.FocusForward)
		}
		h.frame()
		h.frame()
		h.u.now = func() time.Time { return start.Add(idleLock + time.Second) }
		h.frame()
		if !h.u.s.Unlocked {
			t.Fatalf("scroll=%v: locked although there was input a second before", scroll)
		}
	}
}

// The search matches item names and field paths, ignoring case, and follows a reload.
func TestSearch(t *testing.T) {
	h := newHarness(t)
	a := &Item{Path: "/db.yaml", Name: "db.yaml", Outline: &Outline{Fields: []Field{{Path: "postgres.Password"}}}}
	b := &Item{Path: "/mail.yaml", Name: "Mail.yaml", Outline: &Outline{Fields: []Field{{Path: "smtp.user"}}}}
	h.u.s.Items = []*Item{a, b}
	h.u.s.Browse()
	for q, want := range map[string][]*Item{"": {a, b}, "password": {a}, "MAIL": {b}, "smtp.us": {b}, "nothing": nil} {
		h.u.search.SetText(q)
		h.frame()
		if got := h.u.visibleItems(); !slices.Equal(got, want) {
			t.Errorf("%q: %d items", q, len(got))
		}
	}
	// The open item closes when the search no longer lists it.
	h.u.search.SetText("")
	h.frame()
	h.u.selected = a
	h.u.search.SetText("mail")
	h.frame()
	if h.u.selected != nil {
		t.Error("an item filtered out of the list stayed open")
	}
	b.Outline = &Outline{Fields: []Field{{Path: "smtp.password"}}}
	h.u.search.SetText("password")
	h.frame()
	if got := h.u.visibleItems(); len(got) != 2 {
		t.Errorf("after the outline changed: %d items", len(got))
	}
}

// A prompt from the worker is shown in the window and answered there; locking answers it
// with "cancelled" so the worker doesn't wait forever.
func TestPromptRoundTrip(t *testing.T) {
	for _, lock := range []bool{false, true} {
		h := newHarness(t)
		h.u.s.Browse()
		type answer struct {
			v  string
			ok bool
		}
		got := make(chan answer, 1)
		go func() {
			v, ok := h.u.Secret("PIN?", func() bool { return true })
			got <- answer{v, ok}
		}()
		for deadline := time.Now().Add(5 * time.Second); h.u.prompt == nil; {
			if time.Now().After(deadline) {
				t.Fatal("prompt not shown")
			}
			time.Sleep(5 * time.Millisecond)
			h.u.drain()
		}
		h.frame()
		if lock {
			h.u.lock()
		} else {
			h.u.prompt.ed.SetText("1234")
			h.u.answer(h.u.prompt.ed.Text(), true)
		}
		a := <-got
		if lock && a.ok || !lock && (a != answer{"1234", true}) {
			t.Fatalf("lock=%v: %+v", lock, a)
		}
	}
}

// Adding folders or key files keeps the list free of duplicates and in order.
func TestAddUnique(t *testing.T) {
	if got := addUnique([]string{"/a", "/b"}, []string{"/b", "/c", "/c"}); !slices.Equal(got, []string{"/a", "/b", "/c"}) {
		t.Fatal(got)
	}
}

// Another item opens at its top, and Settings under a prompt doesn't take input.
func TestDetailScrollAndSettingsUnderPrompt(t *testing.T) {
	h := newHarness(t)
	a := &Item{Path: "/a.yaml", Name: "a.yaml", Outline: &Outline{}}
	b := &Item{Path: "/b.yaml", Name: "b.yaml", Outline: &Outline{}}
	h.u.s.Items = []*Item{a, b}
	h.u.s.Browse()
	h.u.selected = a
	h.frame()
	h.u.detailList.Position.First = 3
	h.u.selected = b
	h.frame()
	if h.u.detailList.Position.First != 0 {
		t.Fatal("the next item opened scrolled down")
	}
	h.frameWith(func(gtx C) { h.u.openSettings(gtx, h.u.btn("side.settings")) })
	h.frame()
	h.u.prompt = &prompt{kind: promptConfirm, msg: "Sure?", reply: make(chan answer, 1)}
	h.frame()
	h.frame()
	for range 8 {
		h.router.MoveFocus(key.FocusForward)
		h.frame()
		for _, k := range []string{"settings.addroot", "settings.rescan", "settings.addkey", "remove:root:0"} {
			if h.router.Source().Focused(h.u.btn(k)) {
				t.Fatalf("Tab reached %s in Settings under the prompt", k)
			}
		}
	}
}

// Field history in the detail pane: loaded from git, expanded, an earlier value revealed.
// Also: an empty value shows as "(empty)", and a second answer to a prompt is ignored.
func TestHistoryInDetail(t *testing.T) {
	need(t, "git")
	h, keyFile := newSopsHarness(t, "a: first\nempty: \"\"\n")
	it := h.u.s.Items[0]
	dir := filepath.Dir(it.Path)
	commit := func(msg string) {
		run(t, dir, keyFile, "git", "add", "app.yaml")
		run(t, dir, keyFile, "git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", msg)
	}
	run(t, dir, keyFile, "git", "init", "-q")
	commit("add")
	run(t, dir, keyFile, "sops", "set", it.Path, `["a"]`, `"second"`)
	commit("rotate")
	h.u.s.Unlock()
	h.waitLoaded()
	h.u.selected = it
	h.frame()
	h.waitLoaded()
	if it.HistoryState != HistoryLoaded || len(it.History.Previous[`["a"]`]) != 1 {
		t.Fatalf("history %v %q", it.HistoryState, it.HistoryErr)
	}
	key := it.Path + "\x00" + `["a"]`
	h.u.expanded[key] = true
	h.u.setRevealAll(it, true)
	h.frame()
	if !h.u.shown(it, key+"\x000") {
		t.Fatal("the earlier value isn't revealed with Reveal all")
	}
	h.u.prompt = &prompt{reply: make(chan answer, 2)}
	h.u.answer("x", true)
	h.u.answer("y", true) // must not panic
}

// A folder given twice on the command line is kept once, and sops' default key file is only
// used if it exists.
func TestStartupDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	dir := t.TempDir()
	u := newUI(func() {}, []string{dir, dir + "/"})
	if len(u.cfg.Roots) != 1 {
		t.Fatalf("roots %q", u.cfg.Roots)
	}
	if len(u.cfg.KeyFiles) != 0 {
		t.Fatalf("a missing default key file was set: %q", u.cfg.KeyFiles)
	}
}

// Settings saved under the app's old name (sops-gui) are picked up.
func TestOldConfigPickedUp(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	os.MkdirAll(filepath.Join(cfg, "sops-gui"), 0o700)
	os.WriteFile(filepath.Join(cfg, "sops-gui", "config.json"), []byte(`{"roots": ["/old/secrets"]}`), 0o600)
	if c := loadConfig(); !slices.Equal(c.Roots, []string{"/old/secrets"}) {
		t.Fatalf("roots %q", c.Roots)
	}
	os.MkdirAll(filepath.Join(cfg, "hush"), 0o700)
	os.WriteFile(filepath.Join(cfg, "hush", "config.json"), []byte(`{"roots": ["/new"]}`), 0o600)
	if c := loadConfig(); !slices.Equal(c.Roots, []string{"/new"}) {
		t.Fatalf("the new config doesn't win: %q", c.Roots)
	}
}

// Fields are grouped by their top-level key; top-level scalars and lists go first.
func TestSections(t *testing.T) {
	got := sections([]Field{{Path: "db.user"}, {Path: "token"}, {Path: "db.pass"}, {Path: "list[0]"}, {Path: "smtp.host"}})
	type row struct {
		title  string
		labels []string
	}
	var rows []row
	for _, s := range got {
		r := row{title: s.title}
		for _, x := range s.rows {
			r.labels = append(r.labels, x.label)
		}
		rows = append(rows, r)
	}
	want := []row{{"", []string{"token", "list[0]"}}, {"db", []string{"user", "pass"}}, {"smtp", []string{"host"}}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("sections = %+v", rows)
	}
	if initials("homelab-sso") != "HS" || initials("ci") != "C" || initials("") != "" {
		t.Fatal("initials")
	}
}

func TestWordEdge(t *testing.T) {
	for _, c := range []struct {
		s       string
		i       int
		forward bool
		want    int
	}{
		{"foo bar", 7, false, 4},
		{"foo bar  ", 9, false, 4},
		{"db/password", 11, false, 3},
		{"foo bar", 0, true, 3},
		{"foo  bar", 3, true, 8},
		{"", 0, false, 0},
		{"ünï cødé", 8, false, 4},
	} {
		if got := wordEdge([]rune(c.s), c.i, c.forward); got != c.want {
			t.Errorf("wordEdge(%q, %d, %v) = %d, want %d", c.s, c.i, c.forward, got, c.want)
		}
	}
}
