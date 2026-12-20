package main

import (
	"fmt"
	"image"
	"image/color"
	"maps"
	"strings"
	"time"

	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// The detail column: an item's fields, history and status.

func (u *UI) detailColumn(gtx C) D {
	return panelFill(gtx, colDetail, func(gtx C) D {
		it := u.selected
		// Another item opens at its top, not at the last one's scroll position.
		if it != u.detailFor {
			u.detailFor, u.detailList.Position = it, layout.Position{}
		}
		if it == nil {
			return layout.Center.Layout(gtx, func(gtx C) D {
				return u.text(gtx, txt{s: "Select an item to view its fields", size: 14, col: colFaint})
			})
		}
		// Opened with age keys: no touch to spend, so load history right away.
		if it.State == Loaded && !it.ViaYubiKey && it.HistoryState == HistoryNone {
			u.s.LoadHistory(it, false)
		}
		blocks := []layout.Widget{u.detailHeader(it), gap(18)}
		if it.State == Loaded {
			blocks = append(blocks, u.fieldBlocks(it)...)
		} else {
			blocks = append(blocks, u.lockedBlocks(it)...)
		}
		return inset(22, 18, 8, 28).Layout(gtx, func(gtx C) D {
			return u.list(&u.detailList).Layout(gtx, len(blocks), func(gtx C, i int) D {
				return inset(0, 10, 0, 0).Layout(gtx, func(gtx C) D { return fullWidth(gtx, blocks[i]) })
			})
		})
	})
}

func (u *UI) detailHeader(it *Item) layout.Widget {
	return func(gtx C) D {
		title := func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return u.badge(gtx, it.Title(), 56) }),
				layout.Rigid(hgap(14)),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: it.Title(), size: 22, col: colText, bold: true}) }),
						layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: it.Name, size: 14, col: colMuted}) }))
				}))
		}
		// In a narrow column the actions get a row of their own, so the title has room.
		narrow := gtx.Constraints.Max.X < gtx.Dp(620)
		menuY := gtx.Dp(22 + 34 + 4)
		if narrow {
			menuY = gtx.Dp(22 + 56 + 12 + 34 + 4)
		}
		actions := func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					if it.State != Loaded {
						return D{}
					}
					label, ic := "Reveal all", icVisibility
					any := u.anyRevealed(it)
					if any {
						label, ic = "Conceal all", icVisibilityOff
					}
					ok, d := u.button(gtx, "detail.reveal", label, "", ic, secondary, 34, true)
					if ok {
						u.setRevealAll(it, !any)
					}
					return d
				}),
				layout.Rigid(hgap(6)),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Dp(40)
					ok, d := u.button(gtx, "detail.more", "", "More actions", icMore, secondary, 34, true)
					if ok {
						u.openMenu(it)
						// Opened from the keyboard: below the button (top right), not wherever the
						// pointer happens to be.
						if c := u.btn("detail.more"); fromKeyboard(gtx, c) {
							u.menu.pos, u.menu.from = image.Pt(u.win.X-gtx.Dp(28), menuY), c
						}
					}
					return d
				}))
		}
		if narrow {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(title),
				layout.Rigid(gap(12)),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return layout.E.Layout(gtx, actions)
				}))
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, title),
			layout.Rigid(hgap(12)),
			layout.Rigid(actions))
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
	case it.State == Failed && offerYubiKey && it.yubiKeyRetry:
		ic, icCol, title, msg = icKey, colWarn, "The YubiKey couldn't open this item", sentence(it.Err)
	case it.State == Failed && offerYubiKey:
		ic, title, msg = icKey, "Your age keys can't open this item", "It's encrypted to a YubiKey, so you can decrypt it with that."
	case it.State == Failed:
		ic, icCol, title, msg = icShield, colError, "Can't decrypt this item", sentence(it.Err)
	case offerYubiKey:
		msg = "Decrypting needs a YubiKey touch."
	case unreachable && s.Browsing && s.EncryptedKeyFiles > 0:
		icCol, title, msg = colFaint, "Not one of your plain age keys", "Your encrypted key file may hold its key. Unlock to use it."
	case unreachable && s.YubiKeyOnly:
		icCol, title, msg = colFaint, "Not encrypted to a YubiKey", "Unlock with your age key files to open this item."
	case unreachable:
		icCol, title, msg = colFaint, "None of your keys can open this item", "It isn't encrypted to your age keys or to a YubiKey."
	case s.AgeCanOpen(it):
		msg = "Your age keys can open it, no touch needed."
	}

	banner := func(gtx C) D {
		return u.banner(gtx, ic, icCol, title, msg, func(gtx C) D {
			switch {
			case it.State == Loading:
				return u.loader(gtx, 20)
			case unreachable && s.Browsing && s.EncryptedKeyFiles > 0:
				ok, d := u.button(gtx, "banner.unlock", "Unlock", "", icKey, primary, 38, !s.Unlocking)
				if ok {
					s.Unlock()
				}
				return d
			case unreachable:
				return D{}
			case offerYubiKey:
				ok, d := u.button(gtx, "banner.yubikey", "Decrypt with YubiKey", "", icKey, primary, 38, !s.Unlocking)
				if ok {
					decrypt()
				}
				return d
			case it.State == Failed:
				ok, d := u.button(gtx, "banner.retry", "Try again", "", nil, secondary, 38, !s.Unlocking)
				if ok {
					s.Decrypt(it, it.ViaYubiKey)
				}
				return d
			}
			ok, d := u.button(gtx, "banner.decrypt", "Decrypt", "", nil, primary, 38, !s.Unlocking)
			if ok {
				decrypt()
			}
			return d
		})
	}

	blocks := []layout.Widget{banner, gap(20)}
	q := strings.ToLower(u.filter)
	nameMatch := q == "" || strings.Contains(strings.ToLower(it.Name), q)
	for _, sec := range u.sectionsOf(it.Outline.Fields) {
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
								return u.monoValue(gtx, "locked:"+it.Path+"\x00"+f.ID, f.Value)
							}
							desc := "Hidden " + name + ", activate to decrypt the item"
							if unreachable {
								desc = ""
							}
							ok, d := u.maskButton(gtx, "lockedmask:"+it.Path+"\x00"+f.ID, desc)
							if ok {
								decrypt()
							}
							return d
						}))
				})
			})
		}
		blocks = append(blocks, u.section(sec.title, rows)...)
	}
	if len(blocks) == 2 && len(it.Outline.Fields) > 0 {
		blocks = append(blocks, u.noFieldsMatch())
	}
	return blocks
}

// noFieldsMatch explains an item whose fields are all hidden by the search.
func (u *UI) noFieldsMatch() layout.Widget {
	return func(gtx C) D {
		return u.text(gtx, txt{s: fmt.Sprintf("No fields match “%s”. Clear the search (Esc) to see all of them.", u.filter), size: 13, col: colFaint, wrap: true})
	}
}

// banner is a card with a round icon, a title, a message and an optional action on the right.
func (u *UI) banner(gtx C, ic *widget.Icon, col color.NRGBA, title, msg string, action layout.Widget) D {
	return u.card(gtx, colCard, 18, 14, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Stack{Alignment: layout.Center}.Layout(gtx,
					layout.Stacked(func(gtx C) D { return circle(gtx, 40, alpha(col, 0x22)) }),
					layout.Stacked(func(gtx C) D { return drawIcon(gtx, ic, 20, col) }))
			}),
			layout.Rigid(hgap(14)),
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: title, size: 15, col: colText, bold: true, wrap: true}) }),
					layout.Rigid(func(gtx C) D {
						if msg == "" {
							return D{}
						}
						return u.text(gtx, txt{s: msg, size: 14, col: colMuted, wrap: true})
					}))
			}),
			layout.Rigid(hgap(12)),
			layout.Rigid(func(gtx C) D {
				if action == nil {
					return D{}
				}
				return action(gtx)
			}),
		)
	})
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

// monoValue shows a value in monospace; key gives it its own text selection state so part
// of it can be selected and copied.
func (u *UI) monoValue(gtx C, key, v string) D {
	if strings.TrimRight(v, "\n") == "" {
		return u.text(gtx, txt{s: "(empty)", size: 13, col: colFaint})
	}
	l := material.Label(u.th, 14, strings.TrimRight(v, "\n"))
	l.Color, l.SelectionColor = colText, alpha(colAccent, 0x60)
	l.Font.Typeface = u.mono
	l.WrapPolicy = text.WrapGraphemes
	l.State = u.selectable(key)
	return l.Layout(gtx)
}

// maskButton draws a hidden value; activating it does what desc says. With no desc it's
// just the mask (nothing to do).
func (u *UI) maskButton(gtx C, key, desc string) (bool, D) {
	if desc == "" {
		return false, inset(1, 3, 1, 3).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: mask, size: 11, col: colFaint, mono: true}) })
	}
	c := u.btn(key)
	clicked := c.Clicked(gtx)
	d := c.Layout(gtx, func(gtx C) D {
		semantic.Button.Add(gtx.Ops)
		semantic.DescriptionOp(desc).Add(gtx.Ops)
		col := colText
		if c.Hovered() || gtx.Focused(c) {
			col = colLink
		}
		return layout.Background{}.Layout(gtx, func(gtx C) D {
			focusRing(gtx, c, gtx.Constraints.Min, 4)
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return inset(1, 3, 1, 3).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: mask, size: 11, col: col, mono: true}) })
		})
	})
	if clicked {
		u.invalidate()
	}
	return clicked, d
}

func (u *UI) fieldBlocks(it *Item) []layout.Widget {
	d := it.Decrypted
	q := strings.ToLower(u.filter)
	nameMatch := q == "" || strings.Contains(strings.ToLower(it.Name), q)
	match := func(p string) bool { return nameMatch || strings.Contains(strings.ToLower(p), q) }
	h := it.History // nil until loaded

	var blocks []layout.Widget
	before := len(blocks)
	for _, sec := range u.sectionsOf(d.Fields) {
		var rows []layout.Widget
		for _, r := range sec.rows {
			f := d.Fields[r.idx]
			if !match(f.Path) {
				continue
			}
			name := r.label
			var prev []Previous
			if h != nil {
				prev = h.Previous[f.ID]
			}
			rows = append(rows, func(gtx C) D { return u.fieldRow(gtx, it, f, name, prev, "") })
		}
		blocks = append(blocks, u.section(sec.title, rows)...)
	}
	if len(blocks) == before && len(d.Fields) > 0 {
		blocks = append(blocks, u.noFieldsMatch(), gap(18))
	}

	// Keys that only exist in earlier commits.
	if h != nil {
		var rows []layout.Widget
		for _, r := range h.Removed {
			if !match(r.Path) {
				continue
			}
			r := r
			note := "Removed in a later commit that couldn't be verified"
			switch {
			case r.SinceLastCommit:
				note = "Removed since the last commit"
			case r.RemovedIn != nil:
				v := r.RemovedIn
				note = fmt.Sprintf("Removed %s  ·  %s  ·  %s", v.Date, v.Short, v.Subject)
			}
			f := Field{ID: "removed\x1f" + r.ID, Path: r.Path, Value: r.Value, Encrypted: true}
			rows = append(rows, func(gtx C) D { return u.fieldRow(gtx, it, f, r.Path, r.Earlier, note) })
		}
		blocks = append(blocks, u.section("Removed fields", rows)...)
	}

	// Footer: integrity, modification time and git history.
	blocks = append(blocks, func(gtx C) D {
		ic, col, msg := icCheck, colOK, "Integrity verified"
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
	switch it.HistoryState {
	case HistoryNone:
		ok, d := u.link(gtx, "history.load:"+it.Path, "Load git history", 12)
		if ok {
			u.s.LoadHistory(it, true)
		}
		return d
	case HistoryLoading:
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return u.loader(gtx, 12) }), layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D { return u.caption(gtx, "Loading git history…", colFaint) }))
	case HistoryFailed:
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return u.text(gtx, txt{s: sentence(it.HistoryErr), size: 12, col: colFaint, wrap: true})
			}),
			layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D {
				if it.HistoryErr == errNoRepo.Error() {
					return D{}
				}
				ok, d := u.link(gtx, "history.retry:"+it.Path, "Retry", 12)
				if ok {
					u.s.LoadHistory(it, it.ViaYubiKey) // the YubiKey only for an item it opened
				}
				return d
			}))
	}
	h := it.History
	if len(h.Versions) == 0 {
		return u.caption(gtx, "Not committed to git yet", colFaint)
	}
	v := h.Versions[0]
	n := fmt.Sprintf("%d commits", len(h.Versions))
	if len(h.Versions) == 1 {
		n = "1 commit"
	}
	if len(h.Versions) == maxCommits {
		n = fmt.Sprintf("last %d commits", maxCommits)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return u.text(gtx, txt{s: fmt.Sprintf("Git history: %s  ·  last commit %s (%s)", n, v.Date, v.Short), size: 12, col: colFaint, wrap: true})
		}),
		layout.Rigid(func(gtx C) D {
			if h.Unreadable == 0 {
				return D{}
			}
			return u.text(gtx, txt{s: fmt.Sprintf("%d couldn't be decrypted or verified (left out)", h.Unreadable), size: 12, col: colWarn, wrap: true})
		}))
}

// fieldRow: label above value, reveal/copy buttons, and an expandable list of earlier values
// from git (like a password manager's password history).
func (u *UI) fieldRow(gtx C, it *Item, f Field, name string, prev []Previous, note string) D {
	key := it.Path + "\x00" + f.ID
	shown := !f.Encrypted || u.shown(it, key)
	toggle := func() { u.reveal[key] = !shown }

	rows := []layout.FlexChild{layout.Rigid(func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.fieldLabel(gtx, name, f, note) }),
					layout.Rigid(gap(3)),
					layout.Rigid(func(gtx C) D {
						if shown {
							return u.monoValue(gtx, key, f.Value)
						}
						ok, d := u.maskButton(gtx, "mask:"+key, "Hidden "+name+", activate to show")
						if ok {
							toggle()
						}
						return d
					}))
			}),
			layout.Rigid(hgap(8)),
			layout.Rigid(func(gtx C) D { return u.valueButtons(gtx, key, name, f.Encrypted, shown, f.Value, toggle) }),
		)
	})}
	// Earlier values span the whole card, below the value and its buttons.
	if len(prev) > 0 {
		open := u.expanded[key]
		t := fmt.Sprintf("%d previous values", len(prev))
		if len(prev) == 1 {
			t = "1 previous value"
		}
		if open {
			t = "Hide history"
		}
		rows = append(rows, layout.Rigid(gap(6)), layout.Rigid(func(gtx C) D {
			ok, d := u.link(gtx, "hist:"+key, t, 12)
			if ok {
				u.expanded[key] = !open
			}
			return d
		}))
		if open {
			rows = append(rows, layout.Rigid(gap(6)), layout.Rigid(func(gtx C) D { return u.historyList(gtx, it, key, name, prev) }))
		}
	}
	return inset(10, 0, 10, 0).Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

// valueButtons are the reveal and copy buttons of a value; name says which (for screen readers).
func (u *UI) valueButtons(gtx C, key, name string, encrypted, shown bool, value string, toggle func()) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if !encrypted {
				return D{}
			}
			ic, eyeDesc := icVisibility, "Show "+name
			if shown {
				ic, eyeDesc = icVisibilityOff, "Hide "+name
			}
			ok, d := u.iconButton(gtx, "eye:"+key, eyeDesc, ic, colMuted)
			if ok {
				toggle()
			}
			return d
		}),
		layout.Rigid(func(gtx C) D {
			ic, col := icCopy, colMuted
			if u.copiedKey == key && u.now().Sub(u.copiedAt) < 1500*time.Millisecond {
				ic, col = icCheck, colOK
				gtx.Execute(op.InvalidateCmd{At: u.copiedAt.Add(1600 * time.Millisecond)})
			}
			ok, d := u.iconButton(gtx, "copy:"+key, "Copy "+name, ic, col)
			if ok {
				if encrypted {
					u.copySecret(gtx, value)
					u.notify("Copied. The clipboard is cleared in 30 seconds.")
				} else {
					u.copy(gtx, value)
				}
				u.copiedKey, u.copiedAt = key, u.now()
			}
			return d
		}))
}

func (u *UI) historyList(gtx C, it *Item, key, name string, prev []Previous) D {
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
											return u.monoValue(gtx, hk, p.Value)
										}
										ok, d := u.maskButton(gtx, "mask:"+hk, fmt.Sprintf("Hidden %s from %s, activate to show", name, p.Version.Date))
										if ok {
											toggle()
										}
										return d
									}))
							}),
							layout.Rigid(hgap(8)),
							layout.Rigid(func(gtx C) D {
								return u.valueButtons(gtx, hk, fmt.Sprintf("%s from %s", name, p.Version.Date), true, shown, p.Value, toggle)
							}))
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

// reload reads an item's file again (see Session.Reload).
func (u *UI) reload(it *Item) {
	u.s.Reload(it, func(err error) {
		// New values start hidden, even where the old ones were revealed.
		u.forgetItem(it)
		if err != nil {
			u.notify(sentence(err.Error()))
		} else {
			u.notify("Reloaded")
		}
	})
}

// reloadedFromDisk is called when the watcher reloaded an item whose file changed.
func (u *UI) reloadedFromDisk(it *Item) {
	u.forgetItem(it) // as for reload
	if it == u.selected {
		u.notify("Reloaded: the file changed on disk")
	}
}

// forgetItem drops what was revealed, expanded or selected in an item, and the sections of
// its old values.
func (u *UI) forgetItem(it *Item) {
	u.sectionCache.first, u.sectionCache.secs = nil, nil
	prefix := it.Path + "\x00"
	isItems := func(k string, _ bool) bool { return strings.HasPrefix(k, prefix) }
	maps.DeleteFunc(u.reveal, isItems)
	maps.DeleteFunc(u.expanded, isItems)
	maps.DeleteFunc(u.sel, func(k string, _ *widget.Selectable) bool { return strings.HasPrefix(k, prefix) })
	delete(u.revealItem, it.Path)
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

// sectionsOf is sections for the item's fields shown, worked out once per field list rather
// than on every frame.
func (u *UI) sectionsOf(fields []Field) []section {
	if len(fields) == 0 {
		return nil
	}
	if c := &u.sectionCache; c.first != &fields[0] || c.n != len(fields) {
		c.first, c.n, c.secs = &fields[0], len(fields), sections(fields)
	}
	return u.sectionCache.secs
}

// sections groups fields like a password manager's sections: nested keys under their
// top-level key, top-level scalars and lists in an untitled first section.
func sections(fields []Field) []section {
	out := []section{{}}
	index := map[string]int{"": 0}
	for i, f := range fields {
		title, name := "", f.Path
		if dot := strings.IndexAny(f.Path, ".["); dot > 0 && f.Path[dot] == '.' {
			title, name = f.Path[:dot], f.Path[dot+1:]
		}
		j, ok := index[title]
		if !ok {
			j = len(out)
			index[title] = j
			out = append(out, section{title: title})
		}
		out[j].rows = append(out[j].rows, sectionRow{i, name})
	}
	if len(out[0].rows) == 0 {
		out = out[1:]
	}
	return out
}
