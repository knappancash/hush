package main

import (
	"fmt"
	"image"
	"image/color"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gioui.org/app"
	"gioui.org/font"
	"gioui.org/font/gofont"
	"gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/rymdport/portal/filechooser"
)

const mask = "●●●●●●●●●●●●"

// UI is the Gio front end: it draws the session's state each frame and turns clicks into
// session calls. It also answers the YubiKey plugin's prompts (Prompter).
type UI struct {
	// invalidate asks for a new frame (the window's Invalidate).
	invalidate func()
	th         *material.Theme
	mono       font.Typeface
	s          *Session
	cfg        appConfig
	queue      chan func()

	clicks map[string]*widget.Clickable
	tags   map[string]*int
	search widget.Editor
	ykBox  widget.Bool

	itemList, detailList, settingsList widget.List

	folder   *string // nil: all items
	selected *Item
	filter   string
	// Per item: whether values are shown by default (Reveal all); per value (item path +
	// field path, plus history index for old values): overrides of that default.
	revealItem map[string]bool
	reveal     map[string]bool
	expanded   map[string]bool
	copiedKey  string
	copiedAt   time.Time

	menu         *menuState
	menuCatch    int
	scrim        int
	prompt       *prompt
	settingsOpen bool
	toast        string
	toastAt      time.Time
}

type menuState struct {
	anchor string
	item   *Item
	pos    image.Point
}

func newUI(invalidate func(), args []string) *UI {
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
	th.Face = fontFamily("sans-serif", "Go")
	th.Palette = material.Palette{Bg: colDetail, Fg: colText, ContrastBg: colAccent, ContrastFg: white}
	th.TextSize = 14
	u := &UI{
		invalidate: invalidate, th: th, mono: fontFamily("monospace", "Go Mono"),
		queue:  make(chan func(), 4096),
		clicks: map[string]*widget.Clickable{}, tags: map[string]*int{},
		revealItem: map[string]bool{}, reveal: map[string]bool{}, expanded: map[string]bool{},
	}
	u.search.SingleLine = true
	u.itemList.Axis = layout.Vertical
	u.detailList.Axis = layout.Vertical
	u.settingsList.Axis = layout.Vertical

	u.cfg = loadConfig()
	if len(args) > 0 {
		u.cfg.Roots = args // folders given on the command line are remembered
		saveConfig(u.cfg)
	}
	if len(u.cfg.Roots) == 0 {
		if wd, err := os.Getwd(); err == nil {
			u.cfg.Roots = []string{wd}
		}
	}
	u.s = NewSession(u.post, invalidate, u)
	u.s.Roots, u.s.KeyFiles, u.s.YubiKeyDecryptAll = u.cfg.Roots, u.cfg.KeyFiles, u.cfg.YubiKeyDecryptAll
	u.s.Scan()
	return u
}

// post runs f on the UI goroutine (before the next frame).
func (u *UI) post(f func()) {
	u.queue <- f
	u.invalidate()
}

func (u *UI) save() {
	u.cfg.Roots, u.cfg.KeyFiles, u.cfg.YubiKeyDecryptAll = u.s.Roots, u.s.KeyFiles, u.s.YubiKeyDecryptAll
	if err := saveConfig(u.cfg); err != nil {
		u.notify("Couldn't save settings: " + err.Error())
	}
}

func (u *UI) run(w *app.Window) error {
	var ops op.Ops
	for {
		switch e := w.Event().(type) {
		case app.DestroyEvent:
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
		select {
		case f := <-u.queue:
			f()
		default:
			return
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

func (u *UI) layout(gtx C) {
	paint.Fill(gtx.Ops, colDetail)
	u.globalKeys(gtx)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: &u.menuCatch, Kinds: pointer.Press})
		if !ok {
			break
		}
		if _, ok := ev.(pointer.Event); ok {
			u.menu = nil
		}
	}
	if !u.s.Unlocked {
		u.selected, u.menu = nil, nil
		clear(u.revealItem)
		clear(u.reveal)
		clear(u.expanded)
		u.lockScreen(gtx)
	} else {
		u.vault(gtx)
	}
	if u.settingsOpen {
		u.settingsModal(gtx)
	}
	if u.prompt != nil {
		u.promptModal(gtx)
	}
	u.toastLayer(gtx)
}

func (u *UI) globalKeys(gtx C) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameReturn}, key.Filter{Name: key.NameEnter}, key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		switch {
		case e.Name == key.NameEscape && u.menu != nil:
			u.menu = nil
		case e.Name == key.NameEscape && u.prompt != nil:
			u.answer("", false)
		case e.Name == key.NameEscape && u.settingsOpen:
			u.closeSettings()
		case e.Name != key.NameEscape && !u.s.Unlocked && u.prompt == nil && !u.settingsOpen:
			u.primaryUnlock()
		}
	}
}

// ---------- Widgets ----------

type buttonKind int

const (
	secondary buttonKind = iota
	primary
)

// button draws a button with centered icon and label; it fills the width given to it via
// gtx.Constraints.Min.X. Returns whether it was clicked (and is enabled).
func (u *UI) button(gtx C, key, label string, ic *widget.Icon, kind buttonKind, height unit.Dp, enabled bool) (bool, D) {
	c := u.btn(key)
	clicked := c.Clicked(gtx) && enabled
	d := c.Layout(gtx, func(gtx C) D {
		bg := colButton
		fg := colText
		switch {
		case kind == primary && c.Hovered() && enabled:
			bg, fg = colAccentHi, white
		case kind == primary:
			bg, fg = colAccent, white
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
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return layout.Center.Layout(gtx, func(gtx C) D {
				return inset(0, 14, 0, 14).Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if ic == nil {
								return D{}
							}
							return inset(0, 8, 0, 0).Layout(gtx, func(gtx C) D { return drawIcon(gtx, ic, 16, fg) })
						}),
						layout.Rigid(func(gtx C) D {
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

// iconButton is a borderless icon that shows a background on hover.
func (u *UI) iconButton(gtx C, key string, ic *widget.Icon, col color.NRGBA) (bool, D) {
	c := u.btn(key)
	clicked := c.Clicked(gtx)
	d := c.Layout(gtx, func(gtx C) D {
		size := image.Pt(gtx.Dp(30), gtx.Dp(28))
		gtx.Constraints = layout.Exact(size)
		if c.Hovered() {
			fillRect(gtx, size, 6, colHover)
			col = colText
		}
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
		col := colLink
		if c.Hovered() {
			col = colText
		}
		return u.text(gtx, txt{s: label, size: size, col: col})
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

// ---------- Unlock screen ----------

func (u *UI) primaryUnlock() {
	if len(u.s.Items) == 0 || u.s.Unlocking {
		return
	}
	if len(u.s.KeyFiles) > 0 {
		u.s.Unlock()
	} else {
		u.s.UnlockYubiKeyOnly()
	}
	u.invalidate()
}

func (u *UI) lockScreen(gtx C) D {
	s := u.s
	return panelFill(gtx, colSidebar, func(gtx C) D {
		layout.NE.Layout(gtx, func(gtx C) D {
			return inset(10, 10, 0, 0).Layout(gtx, func(gtx C) D {
				if ok, d := u.iconButton(gtx, "lock.settings", icSettings, colMuted); ok {
					u.openSettings()
					return d
				} else {
					return d
				}
			})
		})
		summary := ""
		switch n := len(s.Items); {
		case len(s.Roots) == 0:
			summary = "No folders selected. Add one in Settings."
		case n == 0:
			summary = "No encrypted files found in " + s.Locations()
		case n == 1:
			summary = "1 encrypted file in " + s.Locations()
		default:
			summary = fmt.Sprintf("%d encrypted files in %s", n, s.Locations())
		}
		return layout.Center.Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return u.logo(gtx, 64) }),
				layout.Rigid(gap(14)),
				layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: "sops-gui", size: 26, col: colText, bold: true}) }),
				layout.Rigid(gap(2)),
				layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: summary, size: 14, col: colMuted}) }),
				layout.Rigid(gap(28)),
				layout.Rigid(func(gtx C) D { return fixedWidth(gtx, 360, u.lockActions) }),
			)
		})
	})
}

func (u *UI) lockActions(gtx C) D {
	s := u.s
	ready := len(s.Items) > 0
	hasKeys := len(s.KeyFiles) > 0
	var rows []layout.FlexChild
	add := func(w layout.Widget) { rows = append(rows, layout.Rigid(w)) }
	full := func(w layout.Widget) layout.Widget {
		return func(gtx C) D { return fullWidth(gtx, w) }
	}

	if s.Unlocking {
		add(func(gtx C) D {
			return layout.Center.Layout(gtx, func(gtx C) D {
				msg := s.PluginMessage
				if msg == "" {
					msg = "Touch your YubiKey…"
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.loader(gtx, 16) }), layout.Rigid(hgap(10)),
					layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: msg, size: 14, col: colText}) }))
			})
		})
	} else {
		label := "Unlock"
		if !hasKeys {
			label = "Unlock with YubiKey"
		}
		add(full(func(gtx C) D {
			ok, d := u.button(gtx, "lock.unlock", label, nil, primary, 38, ready)
			if ok {
				u.primaryUnlock()
			}
			return d
		}))
		if hasKeys {
			add(gap(6))
			add(full(func(gtx C) D {
				ok, d := u.button(gtx, "lock.yubikey", "Unlock with YubiKey only", icKey, secondary, 34, ready)
				if ok {
					u.s.UnlockYubiKeyOnly()
				}
				return d
			}))
		}
		if ready {
			add(gap(10))
			add(func(gtx C) D {
				return layout.Center.Layout(gtx, func(gtx C) D {
					ok, d := u.link(gtx, "lock.browse", "Just browse, decrypt later", 13)
					if ok {
						u.s.Browse()
					}
					return d
				})
			})
		}
	}

	keys := "No age key files set. Add them in Settings."
	switch len(s.KeyFiles) {
	case 0:
	case 1:
		keys = "Age key: " + Tilde(s.KeyFiles[0])
	default:
		keys = fmt.Sprintf("%d age key files", len(s.KeyFiles))
	}
	enc := 0
	for _, f := range s.KeyFiles {
		if IsEncrypted(f) {
			enc++
		}
	}
	if enc == 1 {
		keys += "  ·  unlocks with one YubiKey touch"
	} else if enc > 1 {
		keys += fmt.Sprintf("  ·  unlocks with %d YubiKey touches", enc)
	}
	add(gap(14))
	add(func(gtx C) D { return hline(gtx, colSeparator) })
	add(gap(12))
	add(func(gtx C) D {
		return u.text(gtx, txt{s: keys, size: 12, col: colFaint, align: text.Middle})
	})
	add(gap(2))
	add(func(gtx C) D {
		return u.text(gtx, txt{s: "Items your age keys can't open can then be decrypted with your YubiKey.", size: 12, col: colFaint, wrap: true, align: text.Middle})
	})
	if s.Error != "" {
		add(gap(10))
		add(func(gtx C) D {
			return u.text(gtx, txt{s: s.Error, size: 13, col: colError, wrap: true, align: text.Middle})
		})
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

// ---------- Vault ----------

func (u *UI) vault(gtx C) D {
	// The selected item may be gone after a rescan.
	found := false
	for _, it := range u.s.Items {
		found = found || it == u.selected
	}
	if !found {
		u.selected = nil
	}
	return layout.Flex{}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return fixedWidth(gtx, 232, u.sidebar) }),
		layout.Rigid(func(gtx C) D { return vline(gtx, colBorder) }),
		layout.Rigid(func(gtx C) D { return fixedWidth(gtx, 340, u.itemColumn) }),
		layout.Rigid(func(gtx C) D { return vline(gtx, colBorder) }),
		layout.Flexed(1, u.detailColumn),
	)
}

func (u *UI) sidebar(gtx C) D {
	s := u.s
	return panelFill(gtx, colSidebar, func(gtx C) D {
		return inset(14, 12, 12, 12).Layout(gtx, func(gtx C) D {
			var rows []layout.FlexChild
			add := func(w layout.Widget) { rows = append(rows, layout.Rigid(w)) }
			add(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.logo(gtx, 28) }), layout.Rigid(hgap(10)),
					layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: "sops-gui", size: 16, col: colText, bold: true}) }),
					layout.Rigid(func(gtx C) D {
						ok, d := u.iconButton(gtx, "side.settings", icSettings, colMuted)
						if ok {
							u.openSettings()
						}
						return d
					}),
				)
			})
			add(gap(16))
			add(func(gtx C) D {
				return u.navRow(gtx, "nav:all", icGrid, "All items", len(s.Items), u.folder == nil, func() { u.folder = nil })
			})
			add(gap(14))
			add(func(gtx C) D {
				return inset(0, 0, 4, 8).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: "FOLDERS", size: 11, col: colFaint, bold: true}) })
			})
			var folders []string
			counts := map[string]int{}
			for _, it := range s.Items {
				f := it.Folder()
				if counts[f] == 0 {
					folders = append(folders, f)
				}
				counts[f]++
			}
			for _, f := range folders {
				f := f
				name := f
				if name == "" {
					name = "(top level)"
				}
				add(func(gtx C) D {
					return u.navRow(gtx, "nav:"+f, icFolder, name, counts[f], u.folder != nil && *u.folder == f, func() { u.folder = &f })
				})
			}
			rows = append(rows, layout.Flexed(1, func(gtx C) D { return D{Size: gtx.Constraints.Min} }))

			status, dot := "Unlocked with age keys", colOK
			switch {
			case s.Browsing:
				status, dot = "Browsing, decrypt on request", colFaint
			case s.YubiKeyOnly:
				status = "Unlocked with YubiKey"
			case s.HasYubiKeyKeys():
				status = "Unlocked with age keys + YubiKey"
			}
			add(func(gtx C) D {
				return inset(0, 0, 8, 4).Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return circle(gtx, 7, dot) }), layout.Rigid(hgap(8)),
						layout.Flexed(1, func(gtx C) D { return u.caption(gtx, status, colMuted) }))
				})
			})
			if s.Browsing && len(s.KeyFiles) > 0 {
				add(func(gtx C) D {
					if s.Unlocking {
						return inset(0, 0, 8, 4).Layout(gtx, func(gtx C) D { return u.caption(gtx, "Touch your YubiKey…", colMuted) })
					}
					return inset(0, 0, 6, 0).Layout(gtx, func(gtx C) D {
						return fullWidth(gtx, func(gtx C) D {
							ok, d := u.button(gtx, "side.unlock", "Unlock", nil, primary, 34, true)
							if ok {
								u.s.Unlock()
							}
							return d
						})
					})
				})
			}
			add(func(gtx C) D {
				return fullWidth(gtx, func(gtx C) D {
					ok, d := u.button(gtx, "side.lock", "Lock", icLock, secondary, 34, true)
					if ok {
						u.s.Lock()
					}
					return d
				})
			})
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

func (u *UI) navRow(gtx C, key string, ic *widget.Icon, name string, count int, selected bool, onTap func()) D {
	c := u.btn(key)
	if c.Clicked(gtx) {
		onTap()
		u.invalidate()
	}
	return c.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		bg := color.NRGBA{}
		if selected {
			bg = colNavSel
		} else if c.Hovered() {
			bg = colNavHover
		}
		icCol, textCol := colMuted, colMuted
		if selected {
			icCol, textCol = colAccent, colText
		}
		return background(gtx, bg, 7, func(gtx C) D {
			return inset(7, 10, 7, 8).Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return drawIcon(gtx, ic, 17, icCol) }), layout.Rigid(hgap(10)),
					layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: name, size: 14, col: textCol, bold: selected}) }),
					layout.Rigid(func(gtx C) D { return u.caption(gtx, fmt.Sprint(count), colFaint) }))
			})
		})
	})
}

func (u *UI) visibleItems() []*Item {
	q := strings.ToLower(u.filter)
	var out []*Item
	for _, it := range u.s.Items {
		if u.folder != nil && it.Folder() != *u.folder {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(it.Name), q) && !hasField(it, q) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func hasField(it *Item, q string) bool {
	for _, f := range it.Outline.Fields {
		if strings.Contains(strings.ToLower(f.Path), q) {
			return true
		}
	}
	return false
}

func (u *UI) itemColumn(gtx C) D {
	s := u.s
	return panelFill(gtx, colList, func(gtx C) D {
		return inset(12, 10, 6, 10).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(u.searchBox),
				layout.Rigid(gap(12)),
				layout.Rigid(func(gtx C) D {
					visible := u.visibleItems()
					title := "All items"
					if u.folder != nil {
						title = *u.folder
						if title == "" {
							title = "(top level)"
						}
					}
					return inset(0, 4, 0, 4).Layout(gtx, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: title, size: 15, col: colText, bold: true}) }),
							layout.Rigid(hgap(8)),
							layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: fmt.Sprint(len(visible)), size: 14, col: colFaint}) }),
							layout.Rigid(func(gtx C) D {
								n := s.PendingCount()
								if n == 0 {
									return D{}
								}
								ok, d := u.link(gtx, "list.pending", fmt.Sprintf("Decrypt %d with YubiKey", n), 12)
								if ok {
									s.DecryptPendingWithYubiKey()
								}
								return d
							}),
						)
					})
				}),
				layout.Rigid(gap(6)),
				layout.Flexed(1, func(gtx C) D {
					visible := u.visibleItems()
					return material.List(u.th, &u.itemList).Layout(gtx, len(visible), func(gtx C, i int) D {
						return u.itemRow(gtx, visible[i])
					})
				}),
			)
		})
	})
}

func (u *UI) searchBox(gtx C) D {
	u.filter = u.search.Text()
	return layout.Background{}.Layout(gtx, func(gtx C) D {
		fillRect(gtx, gtx.Constraints.Min, 8, colInput)
		strokeRect(gtx, gtx.Constraints.Min, 8, colBorder)
		return D{Size: gtx.Constraints.Min}
	}, func(gtx C) D {
		return inset(8, 10, 8, 10).Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return drawIcon(gtx, icSearch, 16, colFaint) }), layout.Rigid(hgap(8)),
				layout.Flexed(1, func(gtx C) D {
					e := material.Editor(u.th, &u.search, "Search items and fields")
					e.Color, e.HintColor, e.SelectionColor, e.TextSize = colText, colFaint, alpha(colAccent, 0x60), 14
					return e.Layout(gtx)
				}))
		})
	})
}

func (u *UI) itemRow(gtx C, it *Item) D {
	s := u.s
	key := "row:" + it.Path
	c := u.btn(key)
	if c.Clicked(gtx) {
		u.selected, u.menu = it, nil
		u.invalidate()
	}
	return inset(0, 2, 2, 0).Layout(gtx, func(gtx C) D {
		d := c.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			bg := color.NRGBA{}
			if u.selected == it {
				bg = alpha(colAccent, 0x48)
			} else if c.Hovered() {
				bg = colRowHover
			}
			n := len(it.Outline.Fields)
			sub := fmt.Sprintf("%d fields", n)
			if n == 1 {
				sub = "1 field"
			}
			if f := it.Folder(); f != "" {
				sub = f + "  ·  " + sub
			}
			subCol := colFaint
			if u.selected == it {
				subCol = colMuted
			}
			switch {
			case it.State == Failed && s.YubiKeyPending(it):
				sub, subCol = "Needs your YubiKey", colLink
			case it.State == Failed:
				sub, subCol = "Can't decrypt with your keys", colError
			case it.State == Loaded && !it.Decrypted.MACOK:
				sub, subCol = "Integrity check failed", colWarn
			}
			return background(gtx, bg, 8, func(gtx C) D {
				return inset(10, 10, 10, 10).Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return u.badge(gtx, it.Title(), 34) }),
						layout.Rigid(hgap(12)),
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: it.Title(), size: 14, col: colText, bold: true}) }),
								layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: sub, size: 12.5, col: subCol}) }))
						}),
						layout.Rigid(func(gtx C) D {
							switch {
							case it.State == Loading:
								return inset(0, 0, 0, 8).Layout(gtx, func(gtx C) D { return u.loader(gtx, 14) })
							case it.State == Locked || s.YubiKeyPending(it):
								return inset(0, 0, 0, 8).Layout(gtx, func(gtx C) D { return drawIcon(gtx, icLock, 14, colFaint) })
							}
							return D{}
						}),
					)
				})
			})
		})
		u.rightClickMenu(gtx, key, it, d.Size)
		return d
	})
}

// rightClickMenu opens the file menu on a right-click inside size (in the current
// coordinates) and draws it if it belongs to this anchor.
func (u *UI) rightClickMenu(gtx C, key string, it *Item, size image.Point) {
	tag := u.tag(key)
	for {
		ev, ok := gtx.Event(pointer.Filter{Target: tag, Kinds: pointer.Press})
		if !ok {
			break
		}
		if e, ok := ev.(pointer.Event); ok && e.Buttons.Contain(pointer.ButtonSecondary) {
			u.menu = &menuState{anchor: key, item: it, pos: e.Position.Round()}
			u.invalidate()
		}
	}
	// Pass-through so the row's own click handling still works.
	pass := pointer.PassOp{}.Push(gtx.Ops)
	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, tag)
	area.Pop()
	pass.Pop()
	if u.menu != nil && u.menu.anchor == key {
		u.deferMenu(gtx, u.menu.pos)
	}
}

// deferMenu draws the file menu on top of everything at pos, with a click-outside catcher.
func (u *UI) deferMenu(gtx C, pos image.Point) {
	m := u.menu
	rec := op.Record(gtx.Ops)
	catch := clip.Rect{Min: image.Pt(-100000, -100000), Max: image.Pt(100000, 100000)}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.menuCatch)
	catch.Pop()
	offset(gtx, pos, func(gtx C) {
		gtx.Constraints = layout.Constraints{Min: image.Pt(gtx.Dp(220), 0), Max: image.Pt(gtx.Dp(220), gtx.Dp(400))}
		path := m.item.Path
		run := func(action func(string) error) {
			go func() {
				// Off the UI goroutine: D-Bus activation of a file manager can take a moment.
				if err := action(path); err != nil {
					u.post(func() { u.notify(err.Error()) })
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
			{"Edit with sops", func() { run(SopsEdit) }},
		}
		layout.Background{}.Layout(gtx, func(gtx C) D {
			fillRect(gtx, gtx.Constraints.Min, 8, colCard)
			strokeRect(gtx, gtx.Constraints.Min, 8, colBorder)
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return inset(4, 4, 4, 4).Layout(gtx, func(gtx C) D {
				var rows []layout.FlexChild
				for i, item := range items {
					item := item
					c := u.btn(fmt.Sprintf("menu:%d", i))
					if c.Clicked(gtx) {
						u.menu = nil
						item.do()
						u.invalidate()
					}
					rows = append(rows, layout.Rigid(func(gtx C) D {
						return c.Layout(gtx, func(gtx C) D {
							gtx.Constraints.Min.X = gtx.Constraints.Max.X
							bg := color.NRGBA{}
							if c.Hovered() {
								bg = colHover
							}
							return background(gtx, bg, 6, func(gtx C) D {
								return inset(7, 10, 7, 10).Layout(gtx, func(gtx C) D {
									return u.text(gtx, txt{s: item.label, size: 14, col: colText})
								})
							})
						})
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			})
		})
	})
	op.Defer(gtx.Ops, rec.Stop())
}

func (u *UI) copy(gtx C, s string) {
	gtx.Execute(clipboard.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(s))})
}

// ---------- Detail ----------

func (u *UI) detailColumn(gtx C) D {
	return panelFill(gtx, colDetail, func(gtx C) D {
		it := u.selected
		if it == nil {
			return layout.Center.Layout(gtx, func(gtx C) D {
				return u.text(gtx, txt{s: "Select an item to view its fields", size: 14, col: colFaint})
			})
		}
		// Opened with age keys: no touch to spend, so load history right away.
		if it.State == Loaded && !it.ViaYubiKey {
			u.s.LoadHistory(it)
		}
		blocks := []layout.Widget{u.detailHeader(it), gap(18)}
		if it.State == Loaded {
			blocks = append(blocks, u.fieldBlocks(it)...)
		} else {
			blocks = append(blocks, u.lockedBlocks(it)...)
		}
		return inset(22, 18, 8, 28).Layout(gtx, func(gtx C) D {
			return material.List(u.th, &u.detailList).Layout(gtx, len(blocks), func(gtx C, i int) D {
				return inset(0, 10, 0, 0).Layout(gtx, func(gtx C) D { return fullWidth(gtx, blocks[i]) })
			})
		})
	})
}

func (u *UI) detailHeader(it *Item) layout.Widget {
	return func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return u.badge(gtx, it.Title(), 56) }),
			layout.Rigid(hgap(14)),
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: it.Title(), size: 22, col: colText, bold: true}) }),
					layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: it.Name, size: 14, col: colMuted}) }))
			}),
			layout.Rigid(func(gtx C) D {
				if it.State != Loaded {
					return D{}
				}
				label, ic := "Reveal all", icVisibility
				any := u.anyRevealed(it)
				if any {
					label, ic = "Conceal all", icVisibilityOff
				}
				ok, d := u.button(gtx, "detail.reveal", label, ic, secondary, 34, true)
				if ok {
					u.setRevealAll(it, !any)
				}
				return d
			}),
			layout.Rigid(hgap(6)),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Dp(40)
				ok, d := u.button(gtx, "detail.more", "", icMore, secondary, 34, true)
				if ok {
					u.menu = &menuState{anchor: "detail.more", item: it, pos: image.Pt(0, d.Size.Y+gtx.Dp(4))}
				}
				if u.menu != nil && u.menu.anchor == "detail.more" {
					u.deferMenu(gtx, image.Pt(d.Size.X-gtx.Dp(220), d.Size.Y+gtx.Dp(4)))
				}
				return d
			}),
		)
	}
}

// lockedBlocks: an item that isn't decrypted yet. sops keeps keys in plain text, so its
// fields are listed with masked values below a banner offering how to decrypt it.
func (u *UI) lockedBlocks(it *Item) []layout.Widget {
	s := u.s
	offerYubiKey := s.YubiKeyPending(it)
	unreachable := s.Unreachable(it)
	decrypt := func() {
		if !unreachable {
			s.Decrypt(it, offerYubiKey)
		}
	}

	ic, icCol := icLock, colAccent
	title, msg := "Values are encrypted", ""
	switch {
	case it.State == Loading && it.ViaYubiKey:
		ic, title, msg = icShield, "Touch your YubiKey", s.PluginMessage
		if msg == "" {
			msg = "Waiting for the YubiKey…"
		}
	case it.State == Loading:
		ic, title = icShield, "Decrypting…"
	case it.State == Failed && offerYubiKey:
		ic, title, msg = icKey, "Your age keys can't open this item", "It's encrypted to a YubiKey, so you can decrypt it with that."
	case it.State == Failed:
		ic, icCol, title, msg = icShield, colError, "Can't decrypt this item", it.Err
	case offerYubiKey:
		msg = "Decrypting needs a YubiKey touch."
	case unreachable && s.YubiKeyOnly:
		icCol, title, msg = colFaint, "Not encrypted to a YubiKey", "Unlock with your age key files to open this item."
	case unreachable:
		icCol, title, msg = colFaint, "None of your keys can open this item", "It isn't encrypted to your age keys or to a YubiKey."
	case s.AgeCanOpen(it):
		msg = "Your age keys can open it, no touch needed."
	}

	banner := func(gtx C) D {
		return u.card(gtx, colCard, 18, 14, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return layout.Stack{Alignment: layout.Center}.Layout(gtx,
						layout.Stacked(func(gtx C) D { return circle(gtx, 40, alpha(icCol, 0x22)) }),
						layout.Stacked(func(gtx C) D { return drawIcon(gtx, ic, 20, icCol) }))
				}),
				layout.Rigid(hgap(14)),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: title, size: 15, col: colText, bold: true}) }),
						layout.Rigid(func(gtx C) D {
							if msg == "" {
								return D{}
							}
							return u.text(gtx, txt{s: msg, size: 14, col: colMuted, wrap: true})
						}))
				}),
				layout.Rigid(hgap(12)),
				layout.Rigid(func(gtx C) D {
					switch {
					case it.State == Loading:
						return u.loader(gtx, 20)
					case unreachable:
						return D{}
					case offerYubiKey:
						ok, d := u.button(gtx, "banner.yubikey", "Decrypt with YubiKey", icKey, primary, 38, true)
						if ok {
							decrypt()
						}
						return d
					case it.State == Failed:
						ok, d := u.button(gtx, "banner.retry", "Try again", nil, secondary, 38, true)
						if ok {
							s.Decrypt(it, it.ViaYubiKey)
						}
						return d
					}
					ok, d := u.button(gtx, "banner.decrypt", "Decrypt", nil, primary, 38, true)
					if ok {
						decrypt()
					}
					return d
				}),
			)
		})
	}

	blocks := []layout.Widget{banner, gap(20)}
	q := strings.ToLower(u.filter)
	nameMatch := q == "" || strings.Contains(strings.ToLower(it.Name), q)
	for _, sec := range sections(it.Outline.Fields) {
		var rows []layout.Widget
		for _, r := range sec.rows {
			f := it.Outline.Fields[r.idx]
			if !nameMatch && !strings.Contains(strings.ToLower(f.Path), q) {
				continue
			}
			name := r.label
			rows = append(rows, func(gtx C) D {
				return inset(10, 0, 10, 0).Layout(gtx, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return u.fieldLabel(gtx, name, f, "") }),
						layout.Rigid(gap(3)),
						layout.Rigid(func(gtx C) D {
							if !f.Encrypted {
								return u.monoValue(gtx, f.Value)
							}
							if u.maskButton(gtx, "lockedmask:"+it.Path+f.Path) && !unreachable {
								decrypt()
							}
							return D{Size: image.Pt(0, gtx.Dp(18))}
						}))
				})
			})
		}
		blocks = append(blocks, u.section(sec.title, rows)...)
	}
	return blocks
}

// card draws content on a rounded panel.
func (u *UI) card(gtx C, col color.NRGBA, padX, padY unit.Dp, w layout.Widget) D {
	return background(gtx, col, 10, func(gtx C) D {
		return inset(padY, padX, padY, padX).Layout(gtx, func(gtx C) D { return fullWidth(gtx, w) })
	})
}

// section is an uppercase title above a card of rows separated by lines.
func (u *UI) section(title string, rows []layout.Widget) []layout.Widget {
	if len(rows) == 0 {
		return nil
	}
	var out []layout.Widget
	if title != "" {
		out = append(out, func(gtx C) D {
			return inset(0, 0, 4, 0).Layout(gtx, func(gtx C) D {
				return u.text(gtx, txt{s: strings.ToUpper(title), size: 11.5, col: colFaint, bold: true})
			})
		})
	}
	out = append(out, func(gtx C) D {
		return u.card(gtx, colCard, 16, 2, func(gtx C) D {
			var children []layout.FlexChild
			for i, r := range rows {
				if i > 0 {
					children = append(children, layout.Rigid(func(gtx C) D { return hline(gtx, colSeparator) }))
				}
				children = append(children, layout.Rigid(r))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, children...)
		})
	}, gap(18))
	return out
}

// fieldLabel is the small label above a value, with "not encrypted" and an optional note.
func (u *UI) fieldLabel(gtx C, name string, f Field, note string) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Baseline}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: name, size: 12.5, col: colMuted}) }),
				layout.Rigid(func(gtx C) D {
					if f.Encrypted {
						return D{}
					}
					return inset(0, 0, 0, 8).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: "not encrypted", size: 11, col: colFaint}) })
				}))
		}),
		layout.Rigid(func(gtx C) D {
			if note == "" {
				return D{}
			}
			return u.text(gtx, txt{s: note, size: 11.5, col: colFaint})
		}))
}

func (u *UI) monoValue(gtx C, v string) D {
	return u.text(gtx, txt{s: strings.TrimRight(v, "\n"), size: 14, col: colText, mono: true, wrap: true})
}

// maskButton draws the masked value; returns true when clicked.
func (u *UI) maskButton(gtx C, key string) bool {
	c := u.btn(key)
	clicked := c.Clicked(gtx)
	c.Layout(gtx, func(gtx C) D {
		col := colText
		if c.Hovered() {
			col = colLink
		}
		return u.text(gtx, txt{s: mask, size: 11, col: col, mono: true})
	})
	if clicked {
		u.invalidate()
	}
	return clicked
}

func (u *UI) fieldBlocks(it *Item) []layout.Widget {
	d := it.Decrypted
	q := strings.ToLower(u.filter)
	nameMatch := q == "" || strings.Contains(strings.ToLower(it.Name), q)
	match := func(p string) bool { return nameMatch || strings.Contains(strings.ToLower(p), q) }

	var blocks []layout.Widget
	for _, sec := range sections(d.Fields) {
		var rows []layout.Widget
		for _, r := range sec.rows {
			f := d.Fields[r.idx]
			if !match(f.Path) {
				continue
			}
			name := r.label
			rows = append(rows, func(gtx C) D {
				return u.fieldRow(gtx, it, f, name, PreviousValues(it.Versions, f.Path, f.Value), "")
			})
		}
		blocks = append(blocks, u.section(sec.title, rows)...)
	}

	// Keys that only exist in earlier commits.
	if it.History == HistoryLoaded {
		var rows []layout.Widget
		for _, r := range RemovedFields(it.Versions, d.Fields) {
			if !match(r.Path) {
				continue
			}
			r := r
			note := "Removed since the last commit"
			if v := r.RemovedIn; v != nil {
				note = fmt.Sprintf("Removed %s  ·  %s  ·  %s", v.Date, v.Short, v.Subject)
			}
			f := Field{Path: "removed:" + r.Path, Value: r.Value, Encrypted: true}
			rows = append(rows, func(gtx C) D { return u.fieldRow(gtx, it, f, r.Path, r.Earlier, note) })
		}
		blocks = append(blocks, u.section("Removed fields", rows)...)
	}

	// Footer: integrity, modification time and git history.
	blocks = append(blocks, func(gtx C) D {
		ic, col, msg := icCheck, colOK, "Integrity verified"
		if !d.MACOK {
			ic, col, msg = icShield, colWarn, "Integrity check failed: the file may have been modified outside sops"
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return drawIcon(gtx, ic, 16, col) }), layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D { return u.caption(gtx, msg, col) }), layout.Rigid(hgap(8)),
			layout.Flexed(1, func(gtx C) D {
				return u.caption(gtx, "·  Last modified "+d.LastModified.UTC().Format("2006-01-02 15:04 UTC"), colFaint)
			}))
	}, gap(8), func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return drawIcon(gtx, icHistory, 16, colFaint) }), layout.Rigid(hgap(8)),
			layout.Flexed(1, func(gtx C) D { return u.historyStatus(gtx, it) }))
	}, gap(16))
	return blocks
}

func (u *UI) historyStatus(gtx C, it *Item) D {
	switch it.History {
	case HistoryNone:
		ok, d := u.link(gtx, "history.load:"+it.Path, "Load git history", 12)
		if ok {
			u.s.LoadHistory(it)
		}
		return d
	case HistoryLoading:
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return u.loader(gtx, 12) }), layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D { return u.caption(gtx, "Loading git history…", colFaint) }))
	case HistoryFailed:
		return u.caption(gtx, it.HistoryErr, colFaint)
	}
	if len(it.Versions) == 0 {
		return u.caption(gtx, "Not committed to git yet", colFaint)
	}
	v := it.Versions[0]
	n := fmt.Sprintf("%d commits", len(it.Versions))
	if len(it.Versions) == 1 {
		n = "1 commit"
	}
	failed := 0
	for _, v := range it.Versions {
		if v.Err != nil {
			failed++
		}
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return u.caption(gtx, fmt.Sprintf("Git history: %s  ·  last commit %s (%s)", n, v.Date, v.Short), colFaint)
		}),
		layout.Rigid(func(gtx C) D {
			if failed == 0 {
				return D{}
			}
			return inset(0, 0, 0, 8).Layout(gtx, func(gtx C) D {
				return u.caption(gtx, fmt.Sprintf("·  %d couldn't be decrypted", failed), colWarn)
			})
		}))
}

// fieldRow: label above value, reveal/copy buttons, and an expandable list of earlier values
// from git (like a password manager's password history).
func (u *UI) fieldRow(gtx C, it *Item, f Field, name string, prev []Previous, note string) D {
	key := it.Path + "\x00" + f.Path
	shown := !f.Encrypted || u.shown(it, key)
	toggle := func() { u.reveal[key] = !shown }

	return inset(10, 0, 10, 0).Layout(gtx, func(gtx C) D {
		return layout.Flex{}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				var rows []layout.FlexChild
				add := func(w layout.Widget) { rows = append(rows, layout.Rigid(w)) }
				add(func(gtx C) D { return u.fieldLabel(gtx, name, f, note) })
				add(gap(3))
				add(func(gtx C) D {
					if shown {
						return u.monoValue(gtx, f.Value)
					}
					if u.maskButton(gtx, "mask:"+key) {
						toggle()
					}
					return D{Size: image.Pt(0, gtx.Dp(18))}
				})
				if len(prev) > 0 {
					open := u.expanded[key]
					t := fmt.Sprintf("%d previous values", len(prev))
					if len(prev) == 1 {
						t = "1 previous value"
					}
					if open {
						t = "Hide history"
					}
					add(gap(6))
					add(func(gtx C) D {
						ok, d := u.link(gtx, "hist:"+key, t, 12)
						if ok {
							u.expanded[key] = !open
						}
						return d
					})
					if open {
						add(gap(6))
						add(func(gtx C) D { return u.historyList(gtx, it, key, prev) })
					}
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			}),
			layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D { return u.valueButtons(gtx, key, f.Encrypted, shown, f.Value, toggle) }),
		)
	})
}

// valueButtons are the reveal and copy buttons of a value.
func (u *UI) valueButtons(gtx C, key string, encrypted, shown bool, value string, toggle func()) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if !encrypted {
				return D{}
			}
			ic := icVisibility
			if shown {
				ic = icVisibilityOff
			}
			ok, d := u.iconButton(gtx, "eye:"+key, ic, colMuted)
			if ok {
				toggle()
			}
			return d
		}),
		layout.Rigid(func(gtx C) D {
			ic, col := icCopy, colMuted
			if u.copiedKey == key && time.Since(u.copiedAt) < 1500*time.Millisecond {
				ic, col = icCheck, colOK
				gtx.Execute(op.InvalidateCmd{At: u.copiedAt.Add(1600 * time.Millisecond)})
			}
			ok, d := u.iconButton(gtx, "copy:"+key, ic, col)
			if ok {
				u.copy(gtx, value)
				u.copiedKey, u.copiedAt = key, time.Now()
			}
			return d
		}))
}

func (u *UI) historyList(gtx C, it *Item, key string, prev []Previous) D {
	return background(gtx, colHistory, 8, func(gtx C) D {
		return inset(4, 6, 4, 12).Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			var rows []layout.FlexChild
			for k, p := range prev {
				k, p := k, p
				hk := fmt.Sprintf("%s\x00%d", key, k)
				shown := u.shown(it, hk)
				toggle := func() { u.reveal[hk] = !shown }
				if k > 0 {
					rows = append(rows, layout.Rigid(func(gtx C) D { return hline(gtx, colSeparator) }))
				}
				rows = append(rows, layout.Rigid(func(gtx C) D {
					return inset(8, 0, 8, 0).Layout(gtx, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D {
								return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
									layout.Rigid(func(gtx C) D {
										return u.text(gtx, txt{s: fmt.Sprintf("%s  ·  %s  ·  %s", p.Version.Date, p.Version.Short, p.Version.Subject), size: 11.5, col: colFaint})
									}),
									layout.Rigid(gap(3)),
									layout.Rigid(func(gtx C) D {
										if shown {
											return u.monoValue(gtx, p.Value)
										}
										if u.maskButton(gtx, "mask:"+hk) {
											toggle()
										}
										return D{Size: image.Pt(0, gtx.Dp(18))}
									}))
							}),
							layout.Rigid(func(gtx C) D { return u.valueButtons(gtx, hk, true, shown, p.Value, toggle) }))
					})
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

// shown: the value's own override if it has one, else the item's Reveal all state.
func (u *UI) shown(it *Item, key string) bool {
	if v, ok := u.reveal[key]; ok {
		return v
	}
	return u.revealItem[it.Path]
}

// anyRevealed reports whether any value of the item is visible.
func (u *UI) anyRevealed(it *Item) bool {
	if u.revealItem[it.Path] {
		return true
	}
	prefix := it.Path + "\x00"
	for k, v := range u.reveal {
		if v && strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// setRevealAll shows or hides every value of the item, dropping per-value overrides.
func (u *UI) setRevealAll(it *Item, show bool) {
	u.revealItem[it.Path] = show
	prefix := it.Path + "\x00"
	for k := range u.reveal {
		if strings.HasPrefix(k, prefix) {
			delete(u.reveal, k)
		}
	}
}

type sectionRow struct {
	idx   int
	label string
}

type section struct {
	title string
	rows  []sectionRow
}

// sections groups fields like a password manager's sections: nested keys under their
// top-level key, top-level scalars and lists in an untitled first section.
func sections(fields []Field) []section {
	out := []section{{}}
	for i, f := range fields {
		title, name := "", f.Path
		if dot := strings.IndexAny(f.Path, ".["); dot > 0 && f.Path[dot] == '.' {
			title, name = f.Path[:dot], f.Path[dot+1:]
		}
		found := false
		for j := range out {
			if out[j].title == title {
				out[j].rows = append(out[j].rows, sectionRow{i, name})
				found = true
				break
			}
		}
		if !found {
			out = append(out, section{title: title, rows: []sectionRow{{i, name}}})
		}
	}
	if len(out[0].rows) == 0 {
		out = out[1:]
	}
	return out
}

// ---------- Overlays ----------

// modal draws a dimmed backdrop (which blocks clicks below) and a centered card.
func (u *UI) modal(gtx C, width unit.Dp, w layout.Widget) {
	paint.FillShape(gtx.Ops, color.NRGBA{A: 0x90}, clip.Rect{Max: gtx.Constraints.Max}.Op())
	area := clip.Rect{Max: gtx.Constraints.Max}.Push(gtx.Ops)
	event.Op(gtx.Ops, &u.scrim)
	area.Pop()
	for {
		if _, ok := gtx.Event(pointer.Filter{Target: &u.scrim, Kinds: pointer.Press}); !ok {
			break
		}
	}
	layout.Center.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Max.X = min(gtx.Constraints.Max.X, gtx.Dp(width))
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		gtx.Constraints.Max.Y = gtx.Constraints.Max.Y * 85 / 100
		return layout.Background{}.Layout(gtx, func(gtx C) D {
			fillRect(gtx, gtx.Constraints.Min, 12, colDetail)
			strokeRect(gtx, gtx.Constraints.Min, 12, colBorder)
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
	if time.Since(u.toastAt) > 2500*time.Millisecond {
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
	u.toast, u.toastAt = msg, time.Now()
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

type answer struct {
	value string
	ok    bool
}

// ask shows p (on the UI goroutine) and blocks the worker until it's answered.
func (u *UI) ask(p *prompt) (string, bool) {
	p.reply = make(chan answer, 1)
	p.ed.SingleLine, p.ed.Submit = true, true
	if p.kind == promptSecret {
		p.ed.Mask = '•'
	}
	u.post(func() { u.prompt = p })
	a := <-p.reply
	return a.value, a.ok
}

func (u *UI) Secret(msg string) (string, bool) { return u.ask(&prompt{kind: promptSecret, msg: msg}) }
func (u *UI) Text(msg string) (string, bool)   { return u.ask(&prompt{kind: promptText, msg: msg}) }

func (u *UI) Confirm(msg, yes, no string) (bool, bool) {
	if no == "" {
		no = "Cancel"
	}
	v, ok := u.ask(&prompt{kind: promptConfirm, msg: msg, yes: yes, no: no})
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
	u.prompt = nil
	p.reply <- answer{v, ok}
	u.invalidate()
}

func (u *UI) promptModal(gtx C) {
	p := u.prompt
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
	if !p.focused && p.kind != promptConfirm {
		gtx.Execute(key.FocusCmd{Tag: &p.ed})
		p.focused = true
	}
	title := map[promptKind]string{promptSecret: "Enter YubiKey PIN", promptText: "Input needed", promptConfirm: "YubiKey"}[p.kind]
	u.modal(gtx, 420, func(gtx C) D {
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
					strokeRect(gtx, gtx.Constraints.Min, 8, colAccent)
					return D{Size: gtx.Constraints.Min}
				}, func(gtx C) D {
					return inset(9, 10, 9, 10).Layout(gtx, func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Constraints.Max.X
						e := material.Editor(u.th, &p.ed, "")
						e.Color, e.SelectionColor, e.TextSize = colText, alpha(colAccent, 0x60), 15
						return e.Layout(gtx)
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
					ok, d := u.button(gtx, "prompt.no", no, nil, secondary, 38, true)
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
					ok, d := u.button(gtx, "prompt.yes", yes, nil, primary, 38, true)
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
}

// ---------- Settings ----------

func (u *UI) openSettings() {
	u.settingsOpen = true
	u.invalidate()
}

func (u *UI) closeSettings() {
	u.settingsOpen = false
	u.save()
}

func (u *UI) settingsModal(gtx C) {
	s := u.s
	u.ykBox.Value = s.YubiKeyDecryptAll
	if u.ykBox.Update(gtx) {
		s.YubiKeyDecryptAll = u.ykBox.Value
		u.save()
	}
	u.modal(gtx, 560, func(gtx C) D {
		var blocks []layout.Widget
		blocks = append(blocks, func(gtx C) D { return u.text(gtx, txt{s: "Settings", size: 18, col: colText, bold: true}) })
		if s.Unlocked {
			blocks = append(blocks, func(gtx C) D { return u.caption(gtx, "Changing these locks the vault.", colMuted) })
		}
		heading := func(t string) layout.Widget {
			return func(gtx C) D {
				return inset(14, 0, 6, 0).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: t, size: 12, col: colMuted, bold: true}) })
			}
		}
		blocks = append(blocks,
			heading("Folders to scan"),
			func(gtx C) D {
				return u.pathList(gtx, "root", s.Roots, icFolder, "No folders yet", func(i int) {
					s.Roots = append(s.Roots[:i:i], s.Roots[i+1:]...)
					u.rescan()
				})
			},
			gap(8),
			func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D {
						return fullWidth(gtx, func(gtx C) D {
							ok, d := u.button(gtx, "settings.addroot", "Add folders…", icFolderOpen, secondary, 34, true)
							if ok {
								u.pick(true)
							}
							return d
						})
					}),
					layout.Rigid(hgap(8)),
					layout.Flexed(1, func(gtx C) D {
						return fullWidth(gtx, func(gtx C) D {
							ok, d := u.button(gtx, "settings.rescan", "Rescan", icRefresh, secondary, 34, true)
							if ok {
								u.rescan()
							}
							return d
						})
					}))
			},
			heading("Age key files"),
			func(gtx C) D {
				return u.pathList(gtx, "key", s.KeyFiles, icKey, "No key files yet", func(i int) {
					s.KeyFiles = append(s.KeyFiles[:i:i], s.KeyFiles[i+1:]...)
					u.keysChanged()
				})
			},
			gap(8),
			func(gtx C) D {
				return fullWidth(gtx, func(gtx C) D {
					ok, d := u.button(gtx, "settings.addkey", "Add key files…", icKey, secondary, 34, true)
					if ok {
						u.pick(false)
					}
					return d
				})
			},
			heading("YubiKey"),
			func(gtx C) D {
				cb := material.CheckBox(u.th, &u.ykBox, "Decrypt everything the YubiKey can right after unlocking")
				cb.Color, cb.IconColor, cb.TextSize = colText, colAccent, 14
				return cb.Layout(gtx)
			},
			func(gtx C) D {
				return inset(4, 0, 0, 0).Layout(gtx, func(gtx C) D {
					return u.text(gtx, txt{s: "Otherwise items your age keys can't open wait for you to choose them.\n" +
						"Touches depend on your key's touch policy:\n" +
						"always: one touch per item\ncached: one touch covers 15 s, so usually one in total\nnever: no touch",
						size: 12, col: colFaint, wrap: true})
				})
			},
			gap(18),
			func(gtx C) D {
				return fullWidth(gtx, func(gtx C) D {
					ok, d := u.button(gtx, "settings.close", "Close", nil, secondary, 36, true)
					if ok {
						u.closeSettings()
					}
					return d
				})
			},
		)
		return material.List(u.th, &u.settingsList).Layout(gtx, len(blocks), func(gtx C, i int) D {
			return inset(0, 8, 0, 0).Layout(gtx, func(gtx C) D { return fullWidth(gtx, blocks[i]) })
		})
	})
}

// pathList shows paths (name first, parent faded) with a remove button each.
func (u *UI) pathList(gtx C, kind string, paths []string, ic *widget.Icon, empty string, remove func(int)) D {
	return layout.Background{}.Layout(gtx, func(gtx C) D {
		fillRect(gtx, gtx.Constraints.Min, 8, colInput)
		strokeRect(gtx, gtx.Constraints.Min, 8, colBorder)
		return D{Size: gtx.Constraints.Min}
	}, func(gtx C) D {
		return inset(4, 6, 4, 12).Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			if len(paths) == 0 {
				return inset(8, 0, 8, 0).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: empty, size: 14, col: colFaint}) })
			}
			var rows []layout.FlexChild
			for i, p := range paths {
				i, p := i, p
				rows = append(rows, layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return drawIcon(gtx, ic, 17, colMuted) }), layout.Rigid(hgap(10)),
						layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: filepath.Base(p), size: 14, col: colText}) }), layout.Rigid(hgap(8)),
						layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: Tilde(filepath.Dir(p)), size: 12, col: colFaint}) }),
						layout.Rigid(func(gtx C) D {
							ok, d := u.iconButton(gtx, fmt.Sprintf("remove:%s:%d", kind, i), icClose, colFaint)
							if ok {
								remove(i)
							}
							return d
						}))
				}))
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

func (u *UI) rescan() {
	u.save()
	u.s.Scan()
}

func (u *UI) keysChanged() {
	u.save()
	u.s.Lock()
}

// pick opens the desktop's native picker (xdg-desktop-portal) without blocking the UI.
func (u *UI) pick(folders bool) {
	start, _ := os.UserHomeDir()
	if folders && len(u.s.Roots) > 0 {
		start = u.s.Roots[len(u.s.Roots)-1]
	} else if !folders && len(u.s.KeyFiles) > 0 {
		start = filepath.Dir(u.s.KeyFiles[len(u.s.KeyFiles)-1])
	}
	title := "Age key files"
	if folders {
		title = "Folders to scan"
	}
	go func() {
		uris, err := filechooser.OpenFile("", title, &filechooser.OpenFileOptions{Directory: folders, Multiple: true, CurrentFolder: start})
		u.post(func() {
			if err != nil {
				u.notify("File picker: " + err.Error())
				return
			}
			var paths []string
			for _, uri := range uris {
				if p, err := url.Parse(uri); err == nil && p.Scheme == "file" {
					paths = append(paths, p.Path)
				}
			}
			if len(paths) == 0 {
				return
			}
			if folders {
				u.s.Roots = addUnique(u.s.Roots, paths)
				u.rescan()
			} else {
				u.s.KeyFiles = addUnique(u.s.KeyFiles, paths)
				u.keysChanged()
			}
		})
	}()
}

func addUnique(list, paths []string) []string {
	for _, p := range paths {
		found := false
		for _, l := range list {
			found = found || l == p
		}
		if !found {
			list = append(list, p)
		}
	}
	return list
}
