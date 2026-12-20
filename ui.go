package main

import (
	"image"
	"image/color"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

const (
	mask = "●●●●●●●●●●●●"
	// clipboardTTL is how long a copied secret stays on the clipboard.
	clipboardTTL = 30 * time.Second
	// idleLock is how long without input before the vault locks itself (if enabled).
	idleLock = 10 * time.Minute
)

// UI is the Gio front end: it draws the session's state each frame and turns input into
// session calls. It also answers the YubiKey plugin's prompts (Prompter).
type UI struct {
	// invalidate asks for a new frame (the window's Invalidate).
	invalidate func()
	// now is the clock (replaceable in tests).
	now  func() time.Time
	th   *material.Theme
	mono font.Typeface
	s    *Session
	cfg  appConfig
	// queue is work posted for the UI goroutine (unbounded, so the worker never blocks).
	queueMu sync.Mutex
	queue   []func()

	clicks  map[string]*widget.Clickable
	tags    map[string]*int
	sel     map[string]*widget.Selectable
	search  widget.Editor
	ykBox   widget.Bool
	idleBox widget.Bool

	itemList, detailList, settingsList, folderList widget.List

	folder   *string // nil: all items
	selected *Item
	// detailFor: the item the detail list's scroll position belongs to.
	detailFor *Item
	filter    string
	// Per item: whether values are shown by default (Reveal all); per value (item path +
	// field path, plus history index for old values): overrides of that default.
	revealItem map[string]bool
	reveal     map[string]bool
	expanded   map[string]bool
	copiedKey  string
	copiedAt   time.Time

	// Pointer position in window coordinates and time of the last input, from a
	// pass-through layer over the whole window.
	pointerTag   int
	pointerPos   image.Point
	lastActivity time.Time
	wasUnlocked  bool
	seen         activitySig
	win          image.Point // window size

	// clip is the secret last put on the clipboard, cleared after clipboardTTL or on lock if
	// the clipboard still holds it. It is also the tag its clipboard read is answered to, so a
	// late answer for an earlier copy can't be taken for this one.
	clip *clipState

	menu      *menuState
	refocus   *widget.Clickable // to focus on the next frame (after a menu closed)
	menuCatch int
	scrim     int
	modalCard int
	// modalDrawn: a dialog was drawn this frame (for tests).
	modalDrawn   bool
	prompt       *prompt
	settingsOpen bool
	// sectionCache: the sections of the field list last shown (see sectionsOf).
	sectionCache struct {
		first *Field
		n     int
		secs  []section
	}
	// Settings saves: saveGen counts them (UI goroutine), savedGen is the newest written
	// (under saveMu), saving waits for them on exit.
	saveMu   sync.Mutex
	saveGen  int
	savedGen int
	saving   sync.WaitGroup
	// settingsFrom: the button that opened Settings from the keyboard (focused again on
	// close); settingsFocused: the dialog's first control got focus.
	settingsFrom       *widget.Clickable
	settingsFocused    bool
	settingsFocusTries int
	toast              string
	toastAt            time.Time
}

type clipState struct {
	value string
	at    time.Time
	// readAt: when the clipboard was asked for its content, to check it still holds value.
	readAt time.Time
}

// clipReadTimeout: if the clipboard doesn't answer by then (it may hold no text, or not be
// readable right now), it's cleared anyway rather than leaving the secret on it.
const clipReadTimeout = 2 * time.Second

func newUI(invalidate func(), args []string) *UI {
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
	th.Face = fontFamily("sans-serif", "Go")
	th.Palette = material.Palette{Bg: colDetail, Fg: colText, ContrastBg: colAccent, ContrastFg: white}
	th.TextSize = 14
	u := &UI{
		invalidate: invalidate, now: time.Now, th: th, mono: fontFamily("monospace", "Go Mono"),
		clicks: map[string]*widget.Clickable{}, tags: map[string]*int{}, sel: map[string]*widget.Selectable{},
		revealItem: map[string]bool{}, reveal: map[string]bool{}, expanded: map[string]bool{},
	}
	u.lastActivity = u.now()
	u.search.SingleLine = true
	u.itemList.Axis = layout.Vertical
	u.detailList.Axis = layout.Vertical
	u.settingsList.Axis = layout.Vertical
	u.folderList.Axis = layout.Vertical

	u.cfg = loadConfig()
	if len(args) > 0 {
		// Folders given on the command line are remembered, as absolute paths so they still
		// work when the app is started from elsewhere.
		u.cfg.Roots = nil
		for _, a := range args {
			if abs, err := filepath.Abs(a); err == nil {
				a = abs
			}
			u.cfg.Roots = addUnique(u.cfg.Roots, []string{a})
		}
		saveConfig(u.cfg)
	}
	u.s = NewSession(u.post, invalidate, u)
	u.s.Roots, u.s.KeyFiles, u.s.YubiKeyDecryptAll = u.cfg.Roots, u.cfg.KeyFiles, u.cfg.YubiKeyDecryptAll
	u.s.Scan()
	return u
}

// post runs f on the UI goroutine (before the next frame).
func (u *UI) post(f func()) {
	u.queueMu.Lock()
	u.queue = append(u.queue, f)
	u.queueMu.Unlock()
	u.invalidate()
}

// save writes the settings in the background (slow storage mustn't stall the window). Saves
// run one at a time, and one that was overtaken by a newer save is skipped, so the newest
// settings always win; the window waits for them before closing.
func (u *UI) save() {
	u.cfg.Roots, u.cfg.KeyFiles, u.cfg.YubiKeyDecryptAll = u.s.Roots, u.s.KeyFiles, u.s.YubiKeyDecryptAll
	c := u.cfg
	c.Roots, c.KeyFiles = slices.Clone(c.Roots), slices.Clone(c.KeyFiles)
	u.saveGen++
	gen := u.saveGen
	u.saving.Add(1)
	go func() {
		defer u.saving.Done()
		u.saveMu.Lock()
		defer u.saveMu.Unlock()
		if gen < u.savedGen {
			return
		}
		u.savedGen = gen
		if err := saveConfig(c); err != nil {
			u.post(func() { u.notify("Couldn't save settings: " + err.Error()) })
		}
	}()
}

func (u *UI) run(w *app.Window) error {
	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
			u.saving.Wait()
			return e.Err
		case app.FrameEvent:
			u.drain()
			gtx := app.NewContext(&ops, e)
			u.layout(gtx)
			e.Frame(gtx.Ops)
		}
	}
}

// drain runs the work posted for the UI goroutine.
func (u *UI) drain() {
	for {
		u.queueMu.Lock()
		q := u.queue
		u.queue = nil
		u.queueMu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, f := range q {
			f()
		}
	}
}

func (u *UI) btn(key string) *widget.Clickable {
	c, ok := u.clicks[key]
	if !ok {
		c = new(widget.Clickable)
		u.clicks[key] = c
	}
	return c
}

func (u *UI) tag(key string) *int {
	t, ok := u.tags[key]
	if !ok {
		t = new(int)
		u.tags[key] = t
	}
	return t
}

func (u *UI) selectable(key string) *widget.Selectable {
	s, ok := u.sel[key]
	if !ok {
		s = new(widget.Selectable)
		u.sel[key] = s
	}
	return s
}

func (u *UI) layout(gtx C) {
	u.modalDrawn = false
	u.win = gtx.Constraints.Max
	paint.Fill(gtx.Ops, colDetail)
	// Unlocking counts as activity, so a lock screen left open a while doesn't lock again
	// right away when unlocked from the keyboard.
	if u.s.Unlocked != u.wasUnlocked {
		u.wasUnlocked = u.s.Unlocked
		u.lastActivity = u.now()
		// Per-item widget state would otherwise pile up over many unlocks and rescans.
		clear(u.clicks)
		clear(u.tags)
		if !u.s.Unlocked {
			u.search.SetText("") // what was searched for isn't left for the next person
			u.filter = ""
			u.sectionCache.first, u.sectionCache.secs = nil, nil // keeps the values reachable
		}
	}
	u.trackPointer(gtx)
	u.clipboardTimer(gtx)
	u.idleLockTimer(gtx)
	u.globalKeys(gtx)

	// While a dialog or menu is open, what's behind it gets no input at all, so Tab and
	// shortcuts stay inside it. A dialog closes the menu.
	if u.settingsOpen || u.prompt != nil {
		u.menu = nil
	}
	content, blocked := gtx, u.settingsOpen || u.prompt != nil || u.menu != nil
	if blocked {
		content = gtx.Disabled()
	}
	if !u.s.Unlocked {
		u.selected, u.menu = nil, nil
		clear(u.revealItem)
		clear(u.reveal)
		clear(u.expanded)
		clear(u.sel)
		u.lockScreen(content)
	} else {
		u.vault(content)
	}
	u.menuLayer(gtx)
	if u.settingsOpen {
		sgtx := gtx
		if u.prompt != nil {
			sgtx = gtx.Disabled() // the prompt above it has the keyboard
		}
		u.settingsModal(sgtx)
	}
	if u.prompt != nil {
		u.promptModal(gtx)
	}
	u.toastLayer(gtx)
	u.noticeActivity(gtx)
	// Focus goes back to a menu's button once the button took input again (after layout,
	// like all focus requests).
	if u.refocus != nil && !blocked {
		gtx.Execute(key.FocusCmd{Tag: u.refocus})
		u.refocus = nil
	} else if u.refocus != nil {
		u.invalidate()
	}

	// On top of everything and pass-through: sees all pointer input without taking it.
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	pass := pointer.PassOp{}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.pointerTag)
	if u.clip != nil {
		event.Op(gtx.Ops, u.clip)
	}
	pass.Pop()
	area.Pop()
}

// trackPointer records where the pointer is (for menus) and when there was input (for
// the idle lock).
func (u *UI) trackPointer(gtx C) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &u.pointerTag, Kinds: pointer.Move | pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok {
			u.pointerPos = e.Position.Round()
			u.lastActivity = u.now()
		}
	}
}

// activitySig is what input that widgets consume changes: list scroll positions and the
// focused widget.
type activitySig struct {
	items, detail, folders, settings [2]int
	focus                            event.Tag
}

// noticeActivity counts scrolling and focus moves (Tab) as activity for the idle lock; the
// pass-through pointer layer and the global shortcuts don't see those.
func (u *UI) noticeActivity(gtx C) {
	pos := func(l *widget.List) [2]int { return [2]int{l.Position.First, l.Position.Offset} }
	sig := activitySig{items: pos(&u.itemList), detail: pos(&u.detailList), folders: pos(&u.folderList), settings: pos(&u.settingsList)}
	for _, c := range u.clicks {
		if gtx.Focused(c) {
			sig.focus = c
		}
	}
	if gtx.Focused(&u.search) {
		sig.focus = &u.search
	}
	for _, s := range u.sel {
		if gtx.Focused(s) {
			sig.focus = s
		}
	}
	if sig != u.seen {
		u.seen, u.lastActivity = sig, u.now()
	}
}

// idleLockTimer locks the vault after idleLock without input, unless disabled.
func (u *UI) idleLockTimer(gtx C) {
	if !u.s.Unlocked || u.cfg.DisableAutoLock {
		return
	}
	deadline := u.lastActivity.Add(idleLock)
	if u.now().Before(deadline) {
		gtx.Execute(op.InvalidateCmd{At: deadline})
		return
	}
	u.lock()
	u.notify("Locked after 10 minutes without activity")
}

// lock locks the vault and clears a secret we put on the clipboard.
func (u *UI) lock() {
	u.s.Lock()
	u.clipDueNow()
}

// clipDueNow clears a secret we put on the clipboard on the next frame.
func (u *UI) clipDueNow() {
	if u.clip != nil {
		u.clip.at = time.Time{}
	}
	u.invalidate()
}

// copySecret puts a secret on the clipboard and schedules clearing it.
func (u *UI) copySecret(gtx C, v string) {
	u.copy(gtx, v)
	u.clip = &clipState{value: v, at: u.now()}
	u.lastActivity = u.now()
}

// copy puts s on the clipboard. It replaces a copied secret, so that one's clearing is
// dropped too (copySecret sets up its own afterwards).
func (u *UI) copy(gtx C, s string) {
	u.clip = nil
	gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(s))})
}

// clipboardTimer clears the clipboard clipboardTTL after a secret was copied (or on lock),
// but only if it still holds that secret, so something copied since isn't lost.
func (u *UI) clipboardTimer(gtx C) {
	c := u.clip
	if c == nil {
		return
	}
	for {
		ev, ok := gtx.Event(transfer.TargetFilter{Target: c, Type: "application/text"})
		if !ok {
			break
		}
		e, ok := ev.(transfer.DataEvent)
		if !ok {
			continue
		}
		r := e.Open()
		data, _ := io.ReadAll(io.LimitReader(r, 1<<20))
		r.Close()
		if string(data) == c.value {
			u.copy(gtx, "")
		}
		u.clip = nil
		return
	}
	due := c.at.Add(clipboardTTL)
	if !c.at.IsZero() && u.now().Before(due) {
		gtx.Execute(op.InvalidateCmd{At: due})
		return
	}
	now := u.now()
	if c.readAt.IsZero() {
		c.readAt = now
		gtx.Execute(clipboard.ReadCmd{Tag: c})
	}
	if now.Before(c.readAt.Add(clipReadTimeout)) {
		gtx.Execute(op.InvalidateCmd{At: c.readAt.Add(clipReadTimeout)})
		return
	}
	u.copy(gtx, "")
	u.clip = nil
}

// described lays out w with a description for screen readers. A description belongs to the
// clip area it's in, so w gets one of its own size (an editor's own clip comes too late).
func described(gtx C, desc string, w layout.Widget) D {
	m := op.Record(gtx.Ops)
	d := w(gtx)
	call := m.Stop()
	defer clip.Rect{Max: d.Size}.Push(gtx.Ops).Pop()
	semantic.DescriptionOp(desc).Add(gtx.Ops)
	call.Add(gtx.Ops)
	return d
}

// fromKeyboard reports whether a click on c that's being handled came from the keyboard
// (Enter or Space) rather than the pointer: a pointer click ends a press in this very frame.
func fromKeyboard(gtx C, c *widget.Clickable) bool {
	h := c.History()
	return len(h) == 0 || !h[len(h)-1].End.Equal(gtx.Now)
}

// buttonFocused reports whether any button or link has keyboard focus.
func (u *UI) buttonFocused(gtx C) bool {
	for _, c := range u.clicks {
		if gtx.Focused(c) {
			return true
		}
	}
	return false
}

func (u *UI) globalKeys(gtx C) {
	filters := []event.Filter{
		key.Filter{Name: key.NameEscape},
		key.Filter{Name: "F", Required: key.ModShortcut},
		key.Filter{Name: "L", Required: key.ModShortcut},
		// Copy is handled here so selected secrets go through clipboard clearing, and so
		// nothing can be copied out of the PIN field.
		key.Filter{Name: "C", Required: key.ModShortcut},
		key.Filter{Name: "X", Required: key.ModShortcut},
	}
	// Enter unlocks only on the bare lock screen. Registering it while a dialog is open would
	// take the key away from the dialog's text field (the PIN's Enter).
	// Nor while a button has focus: Enter then activates that button.
	if !u.s.Unlocked && u.prompt == nil && !u.settingsOpen && !u.buttonFocused(gtx) {
		filters = append(filters, key.Filter{Name: key.NameReturn}, key.Filter{Name: key.NameEnter})
	}
	// Arrow keys move through the list (or an open menu), unless a text field or a selected
	// value (which moves its caret with them) is using them.
	valueFocused := false
	for _, s := range u.sel {
		valueFocused = valueFocused || gtx.Focused(s)
	}
	if u.s.Unlocked && u.prompt == nil && !u.settingsOpen && !gtx.Focused(&u.search) && !valueFocused {
		filters = append(filters, key.Filter{Name: key.NameUpArrow}, key.Filter{Name: key.NameDownArrow})
	}
	for {
		ev, ok := gtx.Event(filters...)
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		u.lastActivity = u.now()
		switch {
		case e.Name == key.NameEscape && u.menu != nil:
			u.closeMenu()
		case e.Name == key.NameEscape && u.prompt != nil:
			u.answer("", false)
		case e.Name == key.NameEscape && u.settingsOpen:
			u.closeSettings()
		case e.Name == key.NameEscape && (gtx.Focused(&u.search) || u.search.Text() != ""):
			u.search.SetText("")
			gtx.Execute(key.FocusCmd{})
		case e.Name == "F" && u.s.Unlocked && u.prompt == nil && !u.settingsOpen:
			gtx.Execute(key.FocusCmd{Tag: &u.search})
		case e.Name == "L" && u.s.Unlocked:
			u.lock()
		case (e.Name == key.NameUpArrow || e.Name == key.NameDownArrow) && u.menu != nil:
			u.menu.moveFocus(gtx, u, e.Name == key.NameDownArrow)
		case e.Name == key.NameUpArrow:
			u.moveSelection(-1)
		case e.Name == key.NameDownArrow:
			u.moveSelection(1)
		case e.Name == key.NameReturn || e.Name == key.NameEnter:
			u.primaryUnlock()
		case e.Name == "C" || e.Name == "X":
			u.copySelection(gtx, e.Name == "X")
		}
		u.invalidate()
	}
}

// editKeys gives a single-line text field the keys widget.Editor lacks on Linux, taking them
// before the editor sees them: Ctrl+Backspace and Ctrl+Delete delete a word (the editor drops
// them where Ctrl is also the shortcut key), Up and Down move to the start and end (with
// Shift, selecting). In a masked field, Ctrl+Backspace and Ctrl+Delete delete to the start
// or end, so they don't give away where the words are.
func editKeys(gtx C, ed *widget.Editor) {
	for {
		ev, ok := gtx.Event(
			key.Filter{Focus: ed, Name: key.NameDeleteBackward, Required: key.ModShortcut},
			key.Filter{Focus: ed, Name: key.NameDeleteForward, Required: key.ModShortcut},
			key.Filter{Focus: ed, Name: key.NameUpArrow, Optional: key.ModShift},
			key.Filter{Focus: ed, Name: key.NameDownArrow, Optional: key.ModShift},
		)
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		caret, anchor := ed.Selection()
		switch e.Name {
		case key.NameUpArrow, key.NameDownArrow:
			to := 0
			if e.Name == key.NameDownArrow {
				to = ed.Len()
			}
			if !e.Modifiers.Contain(key.ModShift) {
				anchor = to
			}
			ed.SetCaret(to, anchor)
		default:
			if caret != anchor {
				ed.Delete(1) // just the selection
				continue
			}
			to := wordEdge([]rune(ed.Text()), caret, e.Name == key.NameDeleteForward)
			if ed.Mask != 0 {
				to = 0
				if e.Name == key.NameDeleteForward {
					to = ed.Len()
				}
			}
			if to != caret {
				ed.SetCaret(to, caret)
				ed.Delete(1)
			}
		}
	}
}

// wordEdge is where a word deletion from i ends: past the non-word characters next to i and
// then the word, backward or forward. Words are runs of letters and digits.
func wordEdge(r []rune, i int, forward bool) int {
	isWord := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) }
	if forward {
		for i < len(r) && !isWord(r[i]) {
			i++
		}
		for i < len(r) && isWord(r[i]) {
			i++
		}
		return i
	}
	for i > 0 && !isWord(r[i-1]) {
		i--
	}
	for i > 0 && isWord(r[i-1]) {
		i--
	}
	return i
}

// copySelection copies the selected text of a focused value (as a secret, cleared later) or
// of the search field (cut removes it there). In the PIN dialog it does nothing.
func (u *UI) copySelection(gtx C, cut bool) {
	if u.prompt != nil {
		return
	}
	if gtx.Focused(&u.search) {
		if t := u.search.SelectedText(); t != "" {
			u.copy(gtx, t)
			if cut {
				u.search.Insert("")
			}
		}
		return
	}
	for _, sel := range u.sel {
		if gtx.Focused(sel) {
			if t := sel.SelectedText(); t != "" {
				u.copySecret(gtx, t)
				u.notify("Copied. The clipboard is cleared in 30 seconds.")
			}
			return
		}
	}
}

// moveSelection selects the previous/next item in the list and scrolls it into view.
func (u *UI) moveSelection(delta int) {
	visible := u.visibleItems()
	if len(visible) == 0 {
		return
	}
	i := -1
	for j, it := range visible {
		if it == u.selected {
			i = j
		}
	}
	switch {
	case i < 0 && delta > 0:
		i = 0
	case i < 0:
		i = len(visible) - 1
	default:
		i = min(max(i+delta, 0), len(visible)-1)
	}
	u.selected, u.menu = visible[i], nil
	if first := u.itemList.Position.First; i < first || i >= first+u.itemList.Position.Count {
		u.itemList.ScrollTo(i)
	}
}

// Shared widgets.

type buttonKind int

const (
	secondary buttonKind = iota
	primary
)

// focusRing outlines a widget that has keyboard focus.
func focusRing(gtx C, tag event.Tag, size image.Point, radius unit.Dp) {
	if gtx.Focused(tag) {
		strokeRect(gtx, size, radius, colLink)
	}
}

// button draws a button with centered icon and label; it fills the width given to it via
// gtx.Constraints.Min.X. desc names icon-only buttons for screen readers. Returns whether it
// was clicked (and is enabled).
func (u *UI) button(gtx C, key, label, desc string, ic *widget.Icon, kind buttonKind, height unit.Dp, enabled bool) (bool, D) {
	c := u.btn(key)
	if !enabled {
		gtx = gtx.Disabled() // not focusable or clickable
	}
	clicked := c.Clicked(gtx) && enabled
	d := c.Layout(gtx, func(gtx C) D {
		semantic.Button.Add(gtx.Ops)
		if desc != "" {
			semantic.DescriptionOp(desc).Add(gtx.Ops)
		}
		bg := colButton
		fg := colText
		switch {
		case kind == primary && c.Hovered() && enabled:
			bg, fg = colPrimaryHi, white
		case kind == primary:
			bg, fg = colPrimary, white
		case c.Hovered() && enabled:
			bg = colHover
		}
		if !enabled {
			bg, fg = alpha(bg, 0x70), alpha(fg, 0x80)
		}
		gtx.Constraints.Min.Y = gtx.Dp(height)
		return layout.Background{}.Layout(gtx, func(gtx C) D {
			fillRect(gtx, gtx.Constraints.Min, 8, bg)
			if kind == secondary {
				strokeRect(gtx, gtx.Constraints.Min, 8, colBorder)
			}
			focusRing(gtx, c, gtx.Constraints.Min, 8)
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return layout.Center.Layout(gtx, func(gtx C) D {
				return inset(0, 14, 0, 14).Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if ic == nil {
								return D{}
							}
							pad := unit.Dp(8)
							if label == "" {
								pad = 0
							}
							return inset(0, pad, 0, 0).Layout(gtx, func(gtx C) D { return drawIcon(gtx, ic, 16, fg) })
						}),
						layout.Rigid(func(gtx C) D {
							if label == "" {
								return D{}
							}
							return u.text(gtx, txt{s: label, size: 14, col: fg, bold: kind == primary})
						}),
					)
				})
			})
		})
	})
	if clicked {
		u.invalidate()
	}
	return clicked, d
}

// iconButton is a borderless icon that shows a background on hover; desc names it for
// screen readers.
func (u *UI) iconButton(gtx C, key, desc string, ic *widget.Icon, col color.NRGBA) (bool, D) {
	c := u.btn(key)
	clicked := c.Clicked(gtx)
	d := c.Layout(gtx, func(gtx C) D {
		semantic.Button.Add(gtx.Ops)
		semantic.DescriptionOp(desc).Add(gtx.Ops)
		size := image.Pt(gtx.Dp(30), gtx.Dp(28))
		gtx.Constraints = layout.Exact(size)
		if c.Hovered() {
			fillRect(gtx, size, 6, colHover)
			col = colText
		}
		focusRing(gtx, c, size, 6)
		layout.Center.Layout(gtx, func(gtx C) D { return drawIcon(gtx, ic, 17, col) })
		return D{Size: size}
	})
	if clicked {
		u.invalidate()
	}
	return clicked, d
}

// link is clickable text in the link color.
func (u *UI) link(gtx C, key, label string, size unit.Sp) (bool, D) {
	c := u.btn(key)
	clicked := c.Clicked(gtx)
	d := c.Layout(gtx, func(gtx C) D {
		semantic.Button.Add(gtx.Ops)
		col := colLink
		if c.Hovered() || gtx.Focused(c) {
			col = colText
		}
		d := u.text(gtx, txt{s: label, size: size, col: col})
		// The focus ring sits just outside the text, so links stay aligned with what's
		// around them.
		pad := gtx.Dp(3)
		off := op.Offset(image.Pt(-pad, -pad/2)).Push(gtx.Ops)
		focusRing(gtx, c, d.Size.Add(image.Pt(2*pad, pad)), 4)
		off.Pop()
		return d
	})
	if clicked {
		u.invalidate()
	}
	return clicked, d
}

func (u *UI) loader(gtx C, size unit.Dp) D {
	s := gtx.Dp(size)
	gtx.Constraints = layout.Exact(image.Pt(s, s))
	l := material.Loader(u.th)
	l.Color = colAccent
	return l.Layout(gtx)
}

func (u *UI) caption(gtx C, s string, col color.NRGBA) D {
	return u.text(gtx, txt{s: s, size: 12, col: col})
}

// sentence capitalizes the first letter of a message for display.
func sentence(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// list is a scrolling list with a scrollbar that doesn't outshine the content.
func (u *UI) list(l *widget.List) material.ListStyle {
	s := material.List(u.th, l)
	s.Indicator.Color, s.Indicator.HoverColor = alpha(colFaint, 0x50), alpha(colFaint, 0x90)
	return s
}
