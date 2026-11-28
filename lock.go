package main

import (
	"fmt"
	"strings"

	"gioui.org/layout"
	"gioui.org/text"
)

// The unlock screen.

func (u *UI) primaryUnlock() {
	if len(u.s.Items) == 0 || u.s.Unlocking || u.s.Scanning {
		return
	}
	u.lastActivity = u.now()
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
				ok, d := u.iconButton(gtx, "lock.settings", "Settings", icSettings, colMuted)
				if ok {
					u.openSettings(gtx, u.btn("lock.settings"))
				}
				return d
			})
		})
		summary := ""
		switch n := len(s.Items); {
		case s.Scanning:
			summary = "Looking for sops files in " + s.Locations() + "…"
		case len(s.Roots) == 0:
			summary = "Choose the folders with your sops files."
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
	ready := len(s.Items) > 0 && !s.Scanning
	hasKeys := len(s.KeyFiles) > 0
	var rows []layout.FlexChild
	add := func(w layout.Widget) { rows = append(rows, layout.Rigid(w)) }
	full := func(w layout.Widget) layout.Widget {
		return func(gtx C) D { return fullWidth(gtx, w) }
	}

	// First start: nothing to unlock until there's a folder.
	if len(s.Roots) == 0 && !s.Scanning {
		add(full(func(gtx C) D {
			ok, d := u.button(gtx, "lock.addroot", "Add folders…", "", icFolderOpen, primary, 38, true)
			if ok {
				u.pick(true)
			}
			return d
		}))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	}

	if s.Unlocking {
		add(func(gtx C) D {
			return layout.Center.Layout(gtx, func(gtx C) D {
				msg := s.PluginMessage
				if msg == "" {
					msg = "Unlocking…"
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return u.loader(gtx, 16) }), layout.Rigid(hgap(10)),
					layout.Rigid(func(gtx C) D { return u.text(gtx, txt{s: msg, size: 14, col: colText}) }))
			})
		})
		add(gap(8))
		add(func(gtx C) D {
			return layout.Center.Layout(gtx, func(gtx C) D {
				ok, d := u.link(gtx, "lock.cancel", "Cancel", 13)
				if ok {
					u.lock()
				}
				return d
			})
		})
	} else {
		label := "Unlock"
		if !hasKeys {
			label = "Unlock with YubiKey"
		}
		add(full(func(gtx C) D {
			ok, d := u.button(gtx, "lock.unlock", label, "", nil, primary, 38, ready)
			if ok {
				u.primaryUnlock()
			}
			return d
		}))
		if hasKeys {
			add(gap(6))
			add(full(func(gtx C) D {
				ok, d := u.button(gtx, "lock.yubikey", "Unlock with YubiKey only", "", icKey, secondary, 34, ready)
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
	if enc := s.EncryptedKeyFiles; enc == 1 {
		keys += "  ·  unlocks with one YubiKey touch"
	} else if enc > 1 {
		keys += fmt.Sprintf("  ·  unlocks with %d YubiKey touches", enc)
	}
	add(gap(14))
	add(func(gtx C) D { return hline(gtx, colSeparator) })
	add(gap(12))
	add(func(gtx C) D {
		return u.text(gtx, txt{s: keys, size: 12, col: colFaint, wrap: true, align: text.Middle})
	})
	if hasKeys {
		add(gap(2))
		add(func(gtx C) D {
			return u.text(gtx, txt{s: "Items your age keys can't open can then be decrypted with your YubiKey.", size: 12, col: colFaint, wrap: true, align: text.Middle})
		})
	}
	if s.Error != "" {
		add(gap(10))
		add(func(gtx C) D {
			return u.text(gtx, txt{s: sentence(s.Error), size: 13, col: colError, wrap: true, align: text.Middle})
		})
	}
	if n := len(s.ScanProblems); n > 0 {
		// Unreadable folders or broken sops files shouldn't look like an empty vault.
		msg := "Couldn't read:\n" + strings.Join(s.ScanProblems[:min(n, 3)], "\n")
		if n > 3 {
			msg += fmt.Sprintf("\n…and %d more (all listed in Settings)", n-3)
		}
		add(gap(10))
		add(func(gtx C) D { return u.text(gtx, txt{s: msg, size: 12, col: colWarn, wrap: true, align: text.Middle}) })
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}
