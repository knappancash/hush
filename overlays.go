package main

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"time"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// Things drawn on top of the window: menus, dialogs, notices and YubiKey prompts.

// menuState is the open file menu: for which item, and where (window coordinates).
type menuState struct {
	item *Item
	pos  image.Point
	// from: the button that opened it from the keyboard; it gets focus back on close.
	from    *widget.Clickable
	focused bool
	actions int // how many actions it shows
}

// moveFocus moves the keyboard focus to the next (or previous) action, wrapping around.
func (m *menuState) moveFocus(gtx C, u *UI, down bool) {
	cur := -1
	for i := range m.actions {
		if gtx.Focused(u.btn(fmt.Sprintf("menu:%d", i))) {
			cur = i
		}
	}
	next := 0
	switch {
	case cur >= 0 && down:
		next = (cur + 1) % m.actions
	case cur >= 0:
		next = (cur + m.actions - 1) % m.actions
	case !down:
		next = m.actions - 1
	}
	gtx.Execute(key.FocusCmd{Tag: u.btn(fmt.Sprintf("menu:%d", next))})
}

// openMenu opens the file menu for it at the pointer.
func (u *UI) openMenu(it *Item) {
	u.menu = &menuState{item: it, pos: u.pointerPos}
	u.invalidate()
}

// closeMenu closes the file menu, returning focus to the button it was opened from.
func (u *UI) closeMenu() {
	if u.menu != nil && u.menu.from != nil {
		u.refocus = u.menu.from
	}
	u.menu = nil
	u.invalidate()
}

// rowMenu opens the file menu on a right-click inside size (in the current coordinates).
func (u *UI) rowMenu(gtx C, key string, it *Item, size image.Point) {
	tag := u.tag(key)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Buttons.Contain(pointer.ButtonSecondary) {
			u.openMenu(it)
		}
	}
	// Pass-through so the row's own click handling still works.
	pass := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pass.Pop()
}

// menuLayer draws the file menu above the window content, kept inside the window, with a
// backdrop that closes it on a click outside.
func (u *UI) menuLayer(gtx C) {
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &u.menuCatch, Kinds: pointer.Press})
		if !ok {
			break
		}
		if _, ok := ev.(pointer.Event); ok {
			u.closeMenu()
		}
	}
	m := u.menu
	if m == nil {
		return
	}
	catch := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.menuCatch)
	catch.Pop()

	path := m.item.Path
	run := func(action func(string) error) {
		go func() {
			// Off the UI goroutine: D-Bus activation of a file manager can take a moment.
			if err := action(path); err != nil {
				u.post(func() { u.notify(sentence(err.Error())) })
			}
		}()
	}
	items := []struct {
		label string
		do    func()
	}{
		{"Copy path", func() { u.copy(gtx, path); u.notify("Path copied") }},
		{"Show in file manager", func() { run(ShowInFiles) }},
		{"Open terminal here", func() { run(OpenTerminal) }},
		{"Open in editor", func() { run(OpenInEditor) }},
		{"Edit with sops", func() {
			keyFiles := slices.Clone(u.s.KeyFiles)
			run(func(p string) error { return SopsEdit(p, keyFiles) })
		}},
		{"Reload from disk", func() {
			u.reload(m.item)
		}},
	}
	// Lay out off-screen first to know the size, then place it so it fits in the window.
	macro := op.Record(gtx.Ops)
	mgtx := gtx
	mgtx.Constraints = layout.Exact(image.Pt(gtx.Dp(220), 0))
	mgtx.Constraints.Max.Y = gtx.Constraints.Max.Y
	d := layout.Background{}.Layout(mgtx, func(gtx C) D {
		fillRect(gtx, gtx.Constraints.Min, 8, colCard)
		strokeRect(gtx, gtx.Constraints.Min, 8, colBorder)
		return D{Size: gtx.Constraints.Min}
	}, func(gtx C) D {
		return inset(4, 4, 4, 4).Layout(gtx, func(gtx C) D {
			var rows []layout.FlexChild
			m.actions = len(items)
			for i, item := range items {
				item := item
				c := u.btn(fmt.Sprintf("menu:%d", i))
				if c.Clicked(gtx) {
					u.closeMenu()
					item.do()
				}
				rows = append(rows, layout.Rigid(func(gtx C) D {
					return c.Layout(gtx, func(gtx C) D {
						semantic.Button.Add(gtx.Ops)
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						bg := color.NRGBA{}
						if c.Hovered() || gtx.Focused(c) {
							bg = colHover
						}
						d := background(gtx, bg, 6, func(gtx C) D {
							return inset(7, 10, 7, 10).Layout(gtx, func(gtx C) D {
								return u.text(gtx, txt{s: item.label, size: 14, col: colText})
							})
						})
						focusRing(gtx, c, d.Size, 6) // like every other control
						return d
					})
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
	call := macro.Stop()
	// Opened from the keyboard: focus its first action (Tab and Up/Down move on).
	if m.from != nil && !m.focused {
		m.focused = true
		gtx.Execute(key.FocusCmd{Tag: u.btn("menu:0")})
	}
	pos := menuPosition(m.pos, d.Size, gtx.Constraints.Max, gtx.Dp(8))
	defer op.Offset(pos).Push(gtx.Ops).Pop()
	call.Add(gtx.Ops)
}

// menuPosition places a menu of size at the pointer, flipping it left/up where it would
// leave the window (with a margin).
func menuPosition(at, size, window image.Point, margin int) image.Point {
	p := at
	if p.X+size.X > window.X-margin {
		p.X = max(margin, at.X-size.X)
	}
	if p.Y+size.Y > window.Y-margin {
		p.Y = max(margin, at.Y-size.Y)
	}
	return p
}

// modal draws a dimmed backdrop (which blocks clicks below) and a centered card.
// A click on the backdrop calls outside (if set); the card itself catches clicks on its
// empty parts so they don't count as outside.
func (u *UI) modal(gtx C, width unit.Dp, outside func(), w layout.Widget) {
	// Handle backdrop clicks before drawing: once closed, the dialog must not be drawn in
	// this frame, or it would stay on screen until the next input.
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &u.scrim, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Buttons.Contain(pointer.ButtonPrimary) && outside != nil {
			outside()
			u.invalidate()
			return
		}
	}
	u.modalDrawn = true
	paint.FillShape(gtx.Ops, color.NRGBA{A: 0x90}, clip.Rect{Max: gtx.Constraints.Max}.Op())
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.scrim)
	area.Pop()
	layout.Center.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(width))
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		gtx.Constraints.Max.Y = gtx.Constraints.Max.Y * 85 / 100
		return layout.Background{}.Layout(gtx, func(gtx C) D {
			fillRect(gtx, gtx.Constraints.Min, 12, colDetail)
			strokeRect(gtx, gtx.Constraints.Min, 12, colBorder)
			card := clip.Rect{Max: gtx.Constraints.Min}.Push(gtx.Ops)
			event.Op(gtx.Ops, &u.modalCard)
			card.Pop()
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return inset(22, 22, 22, 22).Layout(gtx, w)
		})
	})
}

func (u *UI) toastLayer(gtx C) {
	if u.toast == "" {
		return
	}
	if u.now().Sub(u.toastAt) > 2500*time.Millisecond {
		u.toast = ""
		return
	}
	gtx.Execute(op.InvalidateCmd{At: u.toastAt.Add(2600 * time.Millisecond)})
	layout.S.Layout(gtx, func(gtx C) D {
		return inset(0, 0, 24, 0).Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min = image.Point{}
			return layout.Background{}.Layout(gtx, func(gtx C) D {
				fillRect(gtx, gtx.Constraints.Min, 10, colCard)
				strokeRect(gtx, gtx.Constraints.Min, 10, colBorder)
				return D{Size: gtx.Constraints.Min}
			}, func(gtx C) D {
				return inset(10, 16, 10, 16).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: u.toast, size: 14, col: colText}) })
			})
		})
	})
}

func (u *UI) notify(msg string) {
	u.toast, u.toastAt = msg, u.now()
	u.invalidate()
}

// ---------- Prompts (YubiKey plugin) ----------

type promptKind int

const (
	promptSecret promptKind = iota
	promptText
	promptConfirm
)

type prompt struct {
	kind         promptKind
	msg, yes, no string
	reply        chan answer
	ed           widget.Editor
	focused      bool
}

// setup prepares the reply channel and the input field (Enter submits; PINs are masked).
func (p *prompt) setup() {
	p.reply = make(chan answer, 1)
	p.ed.SingleLine, p.ed.Submit = true, true
	if p.kind == promptSecret {
		p.ed.Mask = '•'
	}
}

type answer struct {
	value string
	ok    bool
}

// ask shows p (on the UI goroutine) and blocks the worker until it's answered. If the
// unlock that asked has ended by then (alive is false), it's answered as cancelled without
// being shown.
func (u *UI) ask(p *prompt, alive func() bool) (string, bool) {
	p.setup()
	u.post(func() {
		if !alive() {
			p.reply <- answer{}
			return
		}
		if u.prompt != nil { // one at a time; the worker only asks one thing at once
			u.prompt.reply <- answer{}
		}
		u.prompt = p
	})
	a := <-p.reply
	return a.value, a.ok
}

func (u *UI) Secret(msg string, alive func() bool) (string, bool) {
	return u.ask(&prompt{kind: promptSecret, msg: msg}, alive)
}

func (u *UI) Text(msg string, alive func() bool) (string, bool) {
	return u.ask(&prompt{kind: promptText, msg: msg}, alive)
}

func (u *UI) Confirm(msg, yes, no string, alive func() bool) (bool, bool) {
	if no == "" {
		no = "Cancel"
	}
	v, ok := u.ask(&prompt{kind: promptConfirm, msg: msg, yes: yes, no: no}, alive)
	return v == "yes", ok
}

// Cancel answers an open prompt as cancelled (on lock).
func (u *UI) Cancel() {
	if u.prompt != nil {
		u.answer("", false)
	}
}

func (u *UI) answer(v string, ok bool) {
	p := u.prompt
	if p == nil {
		return // already answered this frame
	}
	u.prompt = nil
	p.reply <- answer{v, ok}
	u.invalidate()
}

func (u *UI) promptModal(gtx C) {
	p := u.prompt
	editKeys(gtx, &p.ed)
	for {
		ev, ok := p.ed.Update(gtx)
		if !ok {
			break
		}
		if _, ok := ev.(widget.SubmitEvent); ok {
			u.answer(p.ed.Text(), true)
			return
		}
	}
	title := map[promptKind]string{promptSecret: "Enter YubiKey PIN", promptText: "Input needed", promptConfirm: "YubiKey"}[p.kind]
	// Not closed by an outside click: a stray click shouldn't cancel a YubiKey unlock.
	u.modal(gtx, 420, nil, func(gtx C) D {
		var rows []layout.FlexChild
		add := func(w layout.Widget) { rows = append(rows, layout.Rigid(w)) }
		add(func(gtx C) D { return u.text(gtx, txt{s: title, size: 18, col: colText, bold: true}) })
		add(gap(4))
		add(func(gtx C) D { return u.text(gtx, txt{s: p.msg, size: 14, col: colMuted, wrap: true}) })
		add(gap(14))
		if p.kind != promptConfirm {
			add(func(gtx C) D {
				return layout.Background{}.Layout(gtx, func(gtx C) D {
					fillRect(gtx, gtx.Constraints.Min, 8, colInput)
					border := colBorder
					if gtx.Focused(&p.ed) {
						border = colAccent
					}
					strokeRect(gtx, gtx.Constraints.Min, 8, border)
					return D{Size: gtx.Constraints.Min}
				}, func(gtx C) D {
					return inset(9, 10, 9, 10).Layout(gtx, func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						e := material.Editor(u.th, &p.ed, "")
						e.Color, e.SelectionColor, e.TextSize = colText, alpha(colAccent, 0x60), 15
						return described(gtx, p.msg, e.Layout)
					})
				})
			})
			if p.kind == promptSecret {
				add(gap(6))
				add(func(gtx C) D { return u.caption(gtx, "Kept in memory until you lock the vault.", colFaint) })
			}
			add(gap(16))
		}
		yes, no := "Unlock", "Cancel"
		if p.kind == promptText {
			yes = "OK"
		}
		if p.kind == promptConfirm {
			yes, no = p.yes, p.no
		}
		add(func(gtx C) D {
			return layout.Flex{}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D { return D{Size: image.Pt(gtx.Constraints.Min.X, 0)} }),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Dp(90)
					ok, d := u.button(gtx, "prompt.no", no, "", nil, secondary, 38, true)
					if ok {
						if p.kind == promptConfirm {
							u.answer("", true)
						} else {
							u.answer("", false)
						}
					}
					return d
				}),
				layout.Rigid(hgap(8)),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Dp(100)
					ok, d := u.button(gtx, "prompt.yes", yes, "", nil, primary, 38, true)
					if ok {
						if p.kind == promptConfirm {
							u.answer("yes", true)
						} else {
							u.answer(p.ed.Text(), true)
						}
					}
					return d
				}))
		})
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
	// Focus the field (or, asking to confirm, the main button) once it exists (asking before
	// its first layout is ignored); after that, Tab can move on.
	var target event.Tag = &p.ed
	if p.kind == promptConfirm {
		target = u.btn("prompt.yes")
	}
	if !p.focused {
		if gtx.Focused(target) {
			p.focused = true
		} else {
			gtx.Execute(key.FocusCmd{Tag: target})
		}
	}
}
