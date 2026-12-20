package main

import (
	"fmt"
	"image"
	"image/color"
	"slices"
	"strings"

	"gioui.org/io/semantic"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// The vault: sidebar and item list.

func (u *UI) vault(gtx C) D {
	// The selected item may be gone after a rescan.
	found := false
	for _, it := range u.s.Items {
		found = found || it == u.selected
	}
	if !found {
		u.selected = nil
	}
	// The side columns shrink on narrow windows so the detail keeps room.
	win := float32(gtx.Constraints.Max.X) / gtx.Metric.PxPerDp
	side := unit.Dp(min(max(win*0.18, 190), 232))
	list := unit.Dp(min(max(win*0.27, 250), 340))
	return layout.Flex{}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return fixedWidth(gtx, side, u.sidebar) }),
		layout.Rigid(func(gtx C) D { return vline(gtx, colBorder) }),
		layout.Rigid(func(gtx C) D { return fixedWidth(gtx, list, u.itemColumn) }),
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
					layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: "Hush", size: 16, col: colText, bold: true}) }),
					layout.Rigid(func(gtx C) D {
						ok, d := u.iconButton(gtx, "side.settings", "Settings", icSettings, colMuted)
						if ok {
							u.openSettings(gtx, u.btn("side.settings"))
						}
						return d
					}),
				)
			})
			add(gap(16))
			add(func(gtx C) D {
				return u.navRow(gtx, "nav:all", icGrid, "All items", len(s.Items), u.folder == nil, func() { u.folder, u.itemList.Position = nil, layout.Position{} })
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
			// A folder that's gone after a rescan would leave the list empty.
			if u.folder != nil && counts[*u.folder] == 0 && !s.Scanning {
				u.folder = nil
			}
			// Folders scroll on their own, so status and Lock stay visible with many of them.
			rows = append(rows, layout.Flexed(1, func(gtx C) D {
				gtx.Constraints.Min.Y = gtx.Constraints.Max.Y
				return u.list(&u.folderList).Layout(gtx, len(folders), func(gtx C, i int) D {
					f := folders[i]
					name := f
					if name == "" {
						name = "(top level)"
					}
					return u.navRow(gtx, "nav:"+f, icFolder, name, counts[f], u.folder != nil && *u.folder == f, func() { u.folder, u.itemList.Position = &f, layout.Position{} })
				})
			}))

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
						msg := s.PluginMessage
						if msg == "" {
							msg = "Unlocking…"
						}
						return inset(0, 0, 8, 4).Layout(gtx, func(gtx C) D { return u.text(gtx, txt{s: msg, size: 12, col: colMuted, wrap: true}) })
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							// Unlock failures (missing key file, wrong PIN) show here while browsing.
							if s.Error == "" {
								return D{}
							}
							return inset(0, 0, 8, 4).Layout(gtx, func(gtx C) D {
								return u.text(gtx, txt{s: sentence(s.Error), size: 12, col: colError, wrap: true})
							})
						}),
						layout.Rigid(func(gtx C) D {
							return inset(0, 0, 6, 0).Layout(gtx, func(gtx C) D {
								return fullWidth(gtx, func(gtx C) D {
									ok, d := u.button(gtx, "side.unlock", "Unlock", "", nil, primary, 34, true)
									if ok {
										u.s.Unlock()
									}
									return d
								})
							})
						}))
				})
			}
			add(func(gtx C) D {
				return fullWidth(gtx, func(gtx C) D {
					ok, d := u.button(gtx, "side.lock", "Lock", "", icLock, secondary, 34, true)
					if ok {
						u.lock()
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
		semantic.Button.Add(gtx.Ops)
		semantic.SelectedOp(selected).Add(gtx.Ops)
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		bg := color.NRGBA{}
		if selected {
			bg = colNavSel
		} else if c.Hovered() {
			bg = colNavHover
		}
		icCol, textCol, countCol := colMuted, colMuted, colFaint
		if selected {
			icCol, textCol, countCol = colAccent, colText, colMuted // faint is too dim on the selection
		}
		return layout.Background{}.Layout(gtx, func(gtx C) D {
			fillRect(gtx, gtx.Constraints.Min, 7, bg)
			focusRing(gtx, c, gtx.Constraints.Min, 7)
			return D{Size: gtx.Constraints.Min}
		}, func(gtx C) D {
			return inset(7, 10, 7, 8).Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return drawIcon(gtx, ic, 17, icCol) }), layout.Rigid(hgap(10)),
					layout.Flexed(1, func(gtx C) D { return u.text(gtx, txt{s: name, size: 14, col: textCol, bold: selected}) }),
					layout.Rigid(func(gtx C) D { return u.caption(gtx, fmt.Sprint(count), countCol) }))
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
		if q != "" && !strings.Contains(it.searchText(), q) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (u *UI) itemColumn(gtx C) D {
	s := u.s
	// Filtered once per frame, after the search box took its input (Flex lays out the rigid
	// header before the list).
	var visible []*Item
	return panelFill(gtx, colList, func(gtx C) D {
		return inset(12, 10, 6, 10).Layout(gtx, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(u.searchBox),
				layout.Rigid(gap(12)),
				layout.Rigid(func(gtx C) D {
					visible = u.visibleItems()
					// An item filtered out of the list (other folder, search) isn't left
					// open next to it, with values that may have been revealed.
					if u.selected != nil && !slices.Contains(visible, u.selected) {
						u.selected = nil
					}
					title := "All items"
					if u.folder != nil {
						title = *u.folder
						if title == "" {
							title = "(top level)"
						}
					}
					return inset(0, 4, 0, 4).Layout(gtx, func(gtx C) D {
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D {
								// A long folder name gives way (shortened) to the count next to it.
								m := op.Record(gtx.Ops)
								mgtx := gtx
								mgtx.Constraints.Min = image.Point{}
								count := u.text(mgtx, txt{s: fmt.Sprint(len(visible)), size: 14, col: colFaint})
								countOps := m.Stop()
								return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
									layout.Rigid(func(gtx C) D {
										gtx.Constraints.Max.X = max(0, gtx.Constraints.Max.X-count.Size.X-gtx.Dp(16))
										return u.text(gtx, txt{s: title, size: 15, col: colText, bold: true})
									}),
									layout.Rigid(hgap(8)),
									layout.Rigid(func(gtx C) D {
										countOps.Add(gtx.Ops)
										return count
									}))
							}),
							layout.Rigid(hgap(8)),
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
					if len(visible) == 0 {
						msg := "No sops files in these folders. Add folders in Settings."
						if u.filter != "" {
							msg = fmt.Sprintf("Nothing matches “%s”.", u.filter)
						}
						return inset(24, 12, 0, 12).Layout(gtx, func(gtx C) D {
							return u.text(gtx, txt{s: msg, size: 13, col: colFaint, wrap: true, align: text.Middle})
						})
					}
					return u.list(&u.itemList).Layout(gtx, len(visible), func(gtx C, i int) D {
						return u.itemRow(gtx, visible[i])
					})
				}),
			)
		})
	})
}

func (u *UI) searchBox(gtx C) D {
	editKeys(gtx, &u.search)
	if t := u.search.Text(); t != u.filter {
		u.filter, u.lastActivity = t, u.now()
	}
	border := colBorder
	if gtx.Focused(&u.search) {
		border = colAccent
	}
	return layout.Background{}.Layout(gtx, func(gtx C) D {
		fillRect(gtx, gtx.Constraints.Min, 8, colInput)
		strokeRect(gtx, gtx.Constraints.Min, 8, border)
		return D{Size: gtx.Constraints.Min}
	}, func(gtx C) D {
		return inset(8, 10, 8, 10).Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return drawIcon(gtx, icSearch, 16, colFaint) }), layout.Rigid(hgap(8)),
				layout.Flexed(1, func(gtx C) D {
					e := material.Editor(u.th, &u.search, "Search items and fields")
					e.Color, e.HintColor, e.SelectionColor, e.TextSize = colText, colFaint, alpha(colAccent, 0x60), 14
					return described(gtx, "Search items and fields", e.Layout)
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
			semantic.Button.Add(gtx.Ops)
			semantic.SelectedOp(u.selected == it).Add(gtx.Ops)
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			bg := color.NRGBA{}
			if u.selected == it {
				bg = colRowSel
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
			case it.State == Failed && it.Err == ErrNoKey.Error():
				sub, subCol = "No matching key", colError
			case it.State == Failed && it.Err == errIntegrity.Error():
				sub, subCol = "Integrity check failed", colError
			case it.State == Failed:
				sub, subCol = "Couldn't decrypt", colError
			}
			return layout.Background{}.Layout(gtx, func(gtx C) D {
				fillRect(gtx, gtx.Constraints.Min, 8, bg)
				if u.selected == it {
					strokeRect(gtx, gtx.Constraints.Min, 8, alpha(colAccent, 0x90))
				}
				focusRing(gtx, c, gtx.Constraints.Min, 8)
				return D{Size: gtx.Constraints.Min}
			}, func(gtx C) D {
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
		u.rowMenu(gtx, key, it, d.Size)
		return d
	})
}
