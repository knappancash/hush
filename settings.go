package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"github.com/rymdport/portal/filechooser"
)

// The settings dialog and native file pickers.

// openSettings opens the settings dialog from the button from; opened from the keyboard,
// its first control gets focus, and the button gets it back on close.
func (u *UI) openSettings(gtx C, from *widget.Clickable) {
	u.settingsOpen, u.settingsFrom, u.settingsFocused = true, nil, true
	u.settingsList.Position = layout.Position{}
	if fromKeyboard(gtx, from) {
		u.settingsFrom, u.settingsFocused, u.settingsFocusTries = from, false, 0
	}
	u.invalidate()
}

func (u *UI) closeSettings() {
	u.settingsOpen = false
	u.refocus = u.settingsFrom
	u.save()
	u.invalidate()
}

func (u *UI) settingsModal(gtx C) {
	// After layout, like all focus requests: opened from the keyboard, focus the first control
	// (the first folder's remove button, or Add folders). If it isn't in view, give up rather
	// than grab the focus later.
	defer func() {
		if !u.settingsOpen || u.settingsFocused {
			return
		}
		c := u.btn("settings.addroot")
		if len(u.s.Roots) > 0 {
			c = u.btn("remove:root:0")
		}
		u.settingsFocusTries++
		if gtx.Focused(c) || u.settingsFocusTries > 3 {
			u.settingsFocused = true
		} else {
			gtx.Execute(key.FocusCmd{Tag: c})
		}
	}()
	s := u.s
	u.ykBox.Value = s.YubiKeyDecryptAll
	if u.ykBox.Update(gtx) {
		s.YubiKeyDecryptAll = u.ykBox.Value
		u.save()
	}
	u.idleBox.Value = !u.cfg.DisableAutoLock
	if u.idleBox.Update(gtx) {
		u.cfg.DisableAutoLock = !u.idleBox.Value
		u.save()
	}
	u.modal(gtx, 560, u.closeSettings, func(gtx C) D {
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
							ok, d := u.button(gtx, "settings.addroot", "Add folders…", "", icFolderOpen, secondary, 34, true)
							if ok {
								u.pick(true)
							}
							return d
						})
					}),
					layout.Rigid(hgap(8)),
					layout.Flexed(1, func(gtx C) D {
						return fullWidth(gtx, func(gtx C) D {
							ok, d := u.button(gtx, "settings.rescan", "Rescan", "", icRefresh, secondary, 34, true)
							if ok {
								u.rescan()
							}
							return d
						})
					}))
			},
			func(gtx C) D {
				// Everything the last scan couldn't read (the unlock screen shows the first few).
				if len(s.ScanProblems) == 0 {
					return D{}
				}
				msg := "Couldn't read:\n" + strings.Join(s.ScanProblems, "\n")
				return inset(10, 0, 0, 0).Layout(gtx, func(gtx C) D {
					return u.text(gtx, txt{s: msg, size: 12, col: colWarn, wrap: true})
				})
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
					ok, d := u.button(gtx, "settings.addkey", "Add key files…", "", icKey, secondary, 34, true)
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
			heading("Security"),
			func(gtx C) D {
				cb := material.CheckBox(u.th, &u.idleBox, "Lock after 10 minutes without activity")
				cb.Color, cb.IconColor, cb.TextSize = colText, colAccent, 14
				return cb.Layout(gtx)
			},
			func(gtx C) D {
				return inset(4, 0, 0, 0).Layout(gtx, func(gtx C) D {
					return u.text(gtx, txt{s: "Copied secrets are removed from the clipboard after 30 seconds and when the vault locks, unless something else was copied since.",
						size: 12, col: colFaint, wrap: true})
				})
			},
			gap(18),
			func(gtx C) D {
				return fullWidth(gtx, func(gtx C) D {
					ok, d := u.button(gtx, "settings.close", "Close", "", nil, secondary, 36, true)
					if ok {
						u.closeSettings()
					}
					return d
				})
			},
		)
		return u.list(&u.settingsList).Layout(gtx, len(blocks), func(gtx C, i int) D {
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
							ok, d := u.iconButton(gtx, fmt.Sprintf("remove:%s:%d", kind, i), "Remove "+filepath.Base(p), icClose, colFaint)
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
	u.s.Scan() // locks
	u.clipDueNow()
}

func (u *UI) keysChanged() {
	u.save()
	u.lock()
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
			// The portal package already unescaped the URIs, so they're only stripped here
			// (parsing them again would break on names with "%", "#" or "?").
			for _, uri := range uris {
				if p, ok := strings.CutPrefix(uri, "file://"); ok {
					paths = append(paths, p)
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
