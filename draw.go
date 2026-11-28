package main

import (
	"image"
	"image/color"
	"os/exec"
	"strings"
	"unicode"
	"unicode/utf8"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

type (
	C = layout.Context
	D = layout.Dimensions
)

// Palette, styled after desktop password managers: neutral greys, blue accent.
var (
	colSidebar   = rgb(0x16171a)
	colList      = rgb(0x1c1d21)
	colDetail    = rgb(0x222327)
	colCard      = rgb(0x2a2b30)
	colHistory   = rgb(0x24252a)
	colInput     = rgb(0x121316)
	colBorder    = rgb(0x303238)
	colSeparator = rgb(0x36383e)
	colButton    = rgb(0x2c2e34)
	colHover     = rgb(0x35373e)
	colRowHover  = rgb(0x2a2c31)
	colNavSel    = rgb(0x2c2e35)
	colRowSel    = rgb(0x1f2d44) // every text color on it at 4.5:1 or better
	colNavHover  = rgb(0x222328)
	colText      = rgb(0xecedef)
	colMuted     = rgb(0xb3b6be)
	colFaint     = rgb(0x8f939d) // 4.6:1 or better on every panel (WCAG AA)
	colAccent    = rgb(0x3b82f6)
	// Primary buttons: white text at 5.2:1 and 6.7:1 (hover), WCAG AA.
	colPrimary   = rgb(0x2563eb)
	colPrimaryHi = rgb(0x1d4ed8)
	colLink      = rgb(0x7aaeff)
	colOK        = rgb(0x22c55e)
	colWarn      = rgb(0xf59e0b)
	colError     = rgb(0xf87171)
	colLogo      = rgb(0x4f46e5)
	white        = rgb(0xffffff)
)

func rgb(c uint32) color.NRGBA {
	return color.NRGBA{R: uint8(c >> 16), G: uint8(c >> 8), B: uint8(c), A: 0xff}
}

func alpha(c color.NRGBA, a uint8) color.NRGBA { c.A = a; return c }

// Icons (Material Design, from golang.org/x/exp/shiny).
var (
	icVisibility    = mustIcon(icons.ActionVisibility)
	icVisibilityOff = mustIcon(icons.ActionVisibilityOff)
	icCopy          = mustIcon(icons.ContentContentCopy)
	icCheck         = mustIcon(icons.NavigationCheck)
	icFolder        = mustIcon(icons.FileFolder)
	icFolderOpen    = mustIcon(icons.FileFolderOpen)
	icGrid          = mustIcon(icons.ActionViewModule)
	icLock          = mustIcon(icons.ActionLock)
	icKey           = mustIcon(icons.CommunicationVPNKey)
	icShield        = mustIcon(icons.HardwareSecurity)
	icSettings      = mustIcon(icons.ActionSettings)
	icHistory       = mustIcon(icons.ActionHistory)
	icMore          = mustIcon(icons.NavigationMoreHoriz)
	icSearch        = mustIcon(icons.ActionSearch)
	icClose         = mustIcon(icons.NavigationClose)
	icRefresh       = mustIcon(icons.NavigationRefresh)
)

func mustIcon(data []byte) *widget.Icon {
	ic, err := widget.NewIcon(data)
	if err != nil {
		panic(err)
	}
	return ic
}

// fontFamily asks fontconfig for the system's family name for a pattern ("sans-serif",
// "monospace"); Gio's shaper loads system fonts by family name.
func fontFamily(pattern, fallback string) font.Typeface {
	out, err := exec.Command("fc-match", "-f", "%{family[0]}", pattern).Output()
	if err != nil || len(out) == 0 {
		return font.Typeface(fallback)
	}
	return font.Typeface(strings.TrimSpace(string(out)))
}

// fillRect paints a rounded rectangle of the given size.
func fillRect(gtx C, size image.Point, radius unit.Dp, col color.NRGBA) {
	r := gtx.Dp(radius)
	defer clip.UniformRRect(image.Rectangle{Max: size}, r).Push(gtx.Ops).Pop()
	paint.Fill(gtx.Ops, col)
}

// strokeRect outlines a rounded rectangle.
func strokeRect(gtx C, size image.Point, radius unit.Dp, col color.NRGBA) {
	r := gtx.Dp(radius)
	rr := clip.UniformRRect(image.Rectangle{Max: size}, r)
	paint.FillShape(gtx.Ops, col, clip.Stroke{Path: rr.Path(gtx.Ops), Width: float32(gtx.Dp(1))}.Op())
}

// background lays out w on a rounded background filling w's size.
func background(gtx C, col color.NRGBA, radius unit.Dp, w layout.Widget) D {
	return layout.Background{}.Layout(gtx, func(gtx C) D {
		fillRect(gtx, gtx.Constraints.Min, radius, col)
		return D{Size: gtx.Constraints.Min}
	}, w)
}

// panelFill fills the whole available area (a column of the window).
func panelFill(gtx C, col color.NRGBA, w layout.Widget) D {
	gtx.Constraints.Min = gtx.Constraints.Max
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: gtx.Constraints.Max}.Op())
	return w(gtx)
}

func inset(t, r, b, l unit.Dp) layout.Inset {
	return layout.Inset{Top: t, Right: r, Bottom: b, Left: l}
}

func gap(h unit.Dp) layout.Widget {
	return func(gtx C) D { return D{Size: image.Pt(0, gtx.Dp(h))} }
}

func hgap(w unit.Dp) layout.Widget {
	return func(gtx C) D { return D{Size: image.Pt(gtx.Dp(w), 0)} }
}

func hline(gtx C, col color.NRGBA) D {
	size := image.Pt(gtx.Constraints.Max.X, gtx.Dp(1))
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: size}.Op())
	return D{Size: size}
}

func vline(gtx C, col color.NRGBA) D {
	size := image.Pt(gtx.Dp(1), gtx.Constraints.Max.Y)
	paint.FillShape(gtx.Ops, col, clip.Rect{Max: size}.Op())
	return D{Size: size}
}

// drawIcon draws an icon at a fixed size.
func drawIcon(gtx C, ic *widget.Icon, size unit.Dp, col color.NRGBA) D {
	s := gtx.Dp(size)
	gtx.Constraints = layout.Exact(image.Pt(s, s))
	return ic.Layout(gtx, col)
}

// fixedWidth lays out w with an exact width.
func fixedWidth(gtx C, w unit.Dp, wd layout.Widget) D {
	px := gtx.Dp(w)
	gtx.Constraints.Min.X, gtx.Constraints.Max.X = px, px
	return wd(gtx)
}

// fullWidth stretches w to the available width.
func fullWidth(gtx C, w layout.Widget) D {
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return w(gtx)
}

// txt is a styled text run. Single-line ones truncate with an ellipsis.
type txt struct {
	s     string
	size  unit.Sp
	col   color.NRGBA
	bold  bool
	mono  bool
	wrap  bool
	align text.Alignment
}

func (u *UI) text(gtx C, t txt) D {
	l := material.Label(u.th, t.size, t.s)
	l.Color = t.col
	l.Alignment = t.align
	if t.bold {
		l.Font.Weight = font.Bold
	}
	if t.mono {
		l.Font.Typeface = u.mono
	}
	if !t.wrap {
		l.MaxLines = 1
	}
	if t.wrap && t.mono {
		l.WrapPolicy = text.WrapGraphemes
	}
	return l.Layout(gtx)
}

// badgeColors are the item badge backgrounds, picked by a hash of the name; white initials
// on each are at 4.9:1 or better (WCAG AA, also for the small badges in the list).
var badgeColors = []color.NRGBA{
	rgb(0x2563eb), rgb(0x7c3aed), rgb(0xbe185d), rgb(0xc2410c),
	rgb(0x0f766e), rgb(0x15803d), rgb(0xa16207), rgb(0x4f46e5),
}

// initials of a name's first two words ("homelab-sso" -> "HS").
func initials(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == ' ' })
	var b strings.Builder
	for i, w := range words {
		if i == 2 {
			break
		}
		r, _ := utf8.DecodeRuneInString(w)
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// badge draws a rounded square with the item's initials, colored deterministically.
func (u *UI) badge(gtx C, name string, size unit.Dp) D {
	var h uint32 = 5381
	for i := 0; i < len(name); i++ {
		h = h*33 ^ uint32(name[i])
	}
	return u.square(gtx, initials(name), badgeColors[h%uint32(len(badgeColors))], size, 0.24, 0.38)
}

// logo is the app icon, a closed eye, drawn like assets/icon.svg (on a 120 grid).
func (u *UI) logo(gtx C, size unit.Dp) D {
	s := gtx.Dp(size)
	fillRect(gtx, image.Pt(s, s), unit.Dp(float32(size)*28/120), colLogo)
	k := float32(s) / 120
	lid, lash := float32(7), float32(6)
	if size <= 40 { // thicker when small, so it stays legible
		lid, lash = 9, 8
	}
	line := func(w float32, from, ctrl, to f32.Point) {
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(from.Mul(k))
		p.QuadTo(ctrl.Mul(k), to.Mul(k))
		paint.FillShape(gtx.Ops, white, clip.Stroke{Path: p.End(), Width: w * k}.Op())
		for _, end := range []f32.Point{from, to} { // round caps
			r := w * k / 2
			c := end.Mul(k)
			paint.FillShape(gtx.Ops, white, clip.Ellipse{Min: image.Pt(int(c.X-r+.5), int(c.Y-r+.5)), Max: image.Pt(int(c.X+r+.5), int(c.Y+r+.5))}.Op(gtx.Ops))
		}
	}
	line(lid, f32.Pt(30, 56), f32.Pt(60, 84), f32.Pt(90, 56))
	for _, l := range [][4]float32{{42, 68, 37, 79}, {60, 72, 60, 84}, {78, 68, 83, 79}} {
		from, to := f32.Pt(l[0], l[1]), f32.Pt(l[2], l[3])
		line(lash, from, from.Add(to).Mul(.5), to)
	}
	return D{Size: image.Pt(s, s)}
}

func (u *UI) square(gtx C, label string, col color.NRGBA, size unit.Dp, radius, textScale float32) D {
	s := gtx.Dp(size)
	gtx.Constraints = layout.Exact(image.Pt(s, s))
	fillRect(gtx, image.Pt(s, s), unit.Dp(float32(size)*radius), col)
	layout.Center.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Min = image.Point{}
		return u.text(gtx, txt{s: label, size: unit.Sp(float32(size) * textScale), col: white, bold: true})
	})
	return D{Size: image.Pt(s, s)}
}

// circle paints a filled circle of diameter d.
func circle(gtx C, d unit.Dp, col color.NRGBA) D {
	s := gtx.Dp(d)
	paint.FillShape(gtx.Ops, col, clip.Ellipse{Max: image.Pt(s, s)}.Op(gtx.Ops))
	return D{Size: image.Pt(s, s)}
}
