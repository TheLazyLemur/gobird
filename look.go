package main

import (
	"embed"
	"image"
	"image/color"
	"strings"
	"unicode"
	"unicode/utf8"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/font/opentype"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"golang.org/x/exp/shiny/materialdesign/icons"
)

var (
	ink    = rgb(0x1a1b1e)
	faint  = rgb(0x7a7d85)
	chrome = rgb(0xeff0f2) // around the page
	line   = rgb(0xdcdde1)
	paper  = rgb(0xffffff)
	night  = rgb(0x27282c) // what floats over a page
	blue   = rgb(0x2b6cff)
	red    = rgb(0xd03b3b)
	none   = color.NRGBA{}
)

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 255}
}

func faded(c color.NRGBA, alpha uint8) color.NRGBA { c.A = alpha; return c }

var (
	iconBack     = icon(icons.NavigationArrowBack)
	iconForward  = icon(icons.NavigationArrowForward)
	iconReload   = icon(icons.NavigationRefresh)
	iconClose    = icon(icons.NavigationClose)
	iconAdd      = icon(icons.ContentAdd)
	iconUp       = icon(icons.HardwareKeyboardArrowUp)
	iconDown     = icon(icons.HardwareKeyboardArrowDown)
	iconCheck    = icon(icons.NavigationCheck)
	iconGlobe    = icon(icons.ActionLanguage)
	iconLock     = icon(icons.ActionLock)
	iconPointer  = icon(icons.ActionTouchApp)
	iconFolder   = icon(icons.FileFolder)
	iconFile     = icon(icons.EditorInsertDriveFile)
	iconDownload = icon(icons.FileFileDownload)
)

func icon(data []byte) *widget.Icon {
	i, err := widget.NewIcon(data)
	if err != nil {
		panic(err)
	}
	return i
}

//go:embed fonts
var fonts embed.FS

func newTheme() *material.Theme {
	t := material.NewTheme()
	var faces []text.FontFace
	for _, weight := range []string{"Regular", "Medium", "SemiBold"} {
		data, _ := fonts.ReadFile("fonts/Inter-" + weight + ".ttf")
		face, err := opentype.ParseCollection(data)
		if err != nil {
			panic(err)
		}
		faces = append(faces, face...)
	}
	t.Shaper = text.NewShaper(text.WithCollection(faces)) // and what it lacks comes from the system's
	t.Face = "Inter"
	t.Fg, t.ContrastBg, t.TextSize = ink, blue, 14
	return t
}

func (w *window) label(size unit.Sp, c color.NRGBA, s string) layout.Widget {
	l := material.Label(w.theme, size, s)
	l.Color, l.MaxLines = c, 1
	return l.Layout
}

func (w *window) strong(size unit.Sp, c color.NRGBA, s string) layout.Widget {
	l := material.Label(w.theme, size, s)
	l.Color, l.MaxLines, l.Font.Weight = c, 1, font.SemiBold
	return l.Layout
}

func picture(i *widget.Icon, size unit.Dp, c color.NRGBA) layout.Widget {
	return func(g gtx) dims {
		g.Constraints = layout.Exact(image.Pt(g.Dp(size), g.Dp(size)))
		return i.Layout(g, c)
	}
}

func gap(size unit.Dp) layout.FlexChild {
	return layout.Rigid(layout.Spacer{Width: size, Height: size}.Layout)
}

func fill(g gtx, c color.NRGBA) dims {
	defer clip.Rect{Max: g.Constraints.Min}.Push(g.Ops).Pop()
	paint.Fill(g.Ops, c)
	return dims{Size: g.Constraints.Min}
}

func rounded(g gtx, c color.NRGBA, radius unit.Dp) dims {
	size := g.Constraints.Min
	r := min(g.Dp(radius), size.X/2, size.Y/2)
	defer clip.UniformRRect(image.Rectangle{Max: size}, r).Push(g.Ops).Pop()
	paint.Fill(g.Ops, c)
	return dims{Size: size}
}

func outline(g gtx, size image.Point, c color.NRGBA, radius unit.Dp) {
	shape := clip.UniformRRect(image.Rectangle{Max: size}, min(g.Dp(radius), size.X/2, size.Y/2)).Path(g.Ops)
	defer clip.Stroke{Path: shape, Width: float32(g.Dp(1))}.Op().Push(g.Ops).Pop()
	paint.Fill(g.Ops, c)
}

// floating is the background of what lies over a page, with its shadow.
func floating(g gtx, c color.NRGBA, radius unit.Dp) dims {
	size := g.Constraints.Min
	for i := 12; i > 0; i-- {
		d := g.Dp(unit.Dp(i)) * 3 / 2
		area := image.Rect(-d, -d+g.Dp(4), size.X+d, size.Y+d+g.Dp(4))
		shape := clip.UniformRRect(area, g.Dp(radius)+d).Push(g.Ops)
		paint.Fill(g.Ops, color.NRGBA{A: 4})
		shape.Pop()
	}
	rounded(g, c, radius)
	outline(g, size, faded(line, 160), radius)
	return dims{Size: size}
}

// tap is something to click on. It reacts to the pointer.
func tap(g gtx, click *widget.Clickable, c color.NRGBA, radius unit.Dp, content layout.Widget) dims {
	return click.Layout(g, func(g gtx) dims {
		return layout.Background{}.Layout(g, func(g gtx) dims {
			d := rounded(g, c, radius)
			area := clip.Rect{Max: d.Size}.Push(g.Ops)
			pointer.CursorPointer.Add(g.Ops)
			area.Pop()
			veil := color.NRGBA{A: 16}
			if c.A == 255 && int(c.R)+int(c.G)+int(c.B) < 3*128 {
				veil = color.NRGBA{R: 255, G: 255, B: 255, A: 36}
			}
			if click.Pressed() {
				veil.A *= 2
			}
			if click.Hovered() && g.Enabled() {
				rounded(g, veil, radius)
			}
			return d
		}, content)
	})
}

// quiet is a button that is only its picture.
func quiet(click *widget.Clickable, i *widget.Icon, size unit.Dp, c color.NRGBA) layout.Widget {
	return func(g gtx) dims {
		g.Constraints.Min = image.Point{}
		return tap(g, click, none, 20, func(g gtx) dims {
			return layout.UniformInset(6).Layout(g, picture(i, size, c))
		})
	}
}

// button is ink for what is likely meant, and grey for the rest.
func (w *window) button(click *widget.Clickable, likely bool, s string) layout.Widget {
	background, c := rgb(0xe9eaed), ink
	if likely {
		background, c = ink, paper
	}
	return w.pill(click, background, c, s)
}

func (w *window) pill(click *widget.Clickable, background, c color.NRGBA, s string) layout.Widget {
	return func(g gtx) dims {
		return tap(g, click, background, 18, func(g gtx) dims {
			return layout.Inset{Left: 16, Right: 16, Top: 8, Bottom: 8}.Layout(g, func(g gtx) dims {
				l := material.Label(w.theme, 13, s)
				l.Color, l.MaxLines, l.Font.Weight = c, 1, font.Medium
				if g.Constraints.Min.X > 0 {
					return layout.Center.Layout(g, l.Layout)
				}
				return l.Layout(g)
			})
		})
	}
}

func (w *window) field(g gtx, editor *widget.Editor, hint string) dims {
	return layout.Background{}.Layout(g, func(g gtx) dims {
		d := rounded(g, rgb(0xf3f4f6), 10)
		c := line
		if g.Focused(editor) {
			c = blue
		}
		outline(g, d.Size, c, 10)
		return d
	}, func(g gtx) dims {
		return layout.Inset{Left: 12, Right: 12, Top: 8, Bottom: 8}.Layout(g, func(g gtx) dims { return w.edit(g, editor, hint) })
	})
}

func (w *window) edit(g gtx, editor *widget.Editor, hint string) dims {
	g.Constraints.Min.X = g.Constraints.Max.X
	e := material.Editor(w.theme, editor, hint)
	e.HintColor = faint
	return e.Layout(g)
}

// initial is a tile with the first letter of a name. Numbers that follow each other get different colours.
func (w *window) initial(name string, number int, size unit.Dp) layout.Widget {
	colours := []uint32{0x5b7cfa, 0x2fa37c, 0xd9822b, 0xb65fcf, 0xd65a7a, 0x3a96b7}
	first, _ := utf8.DecodeRuneInString(name)
	return func(g gtx) dims {
		g.Constraints = layout.Exact(image.Pt(g.Dp(size), g.Dp(size)))
		rounded(g, rgb(colours[number%len(colours)]), size/3.2)
		return layout.Center.Layout(g, w.strong(unit.Sp(size)*0.5, paper, string(unicode.ToUpper(first))))
	}
}

// siteIcon is that of the page in a tab, or a globe.
func (w *window) siteIcon(v *view) layout.Widget {
	return func(g gtx) dims {
		site := v.icon()
		if site == nil {
			return picture(iconGlobe, 16, faint)(g)
		}
		r := w.row(v)
		if r.icon != site {
			r.icon, r.iconImage = site, paint.NewImageOp(site)
		}
		size := g.Dp(16)
		scale := float32(size) / float32(max(site.Rect.Dx(), site.Rect.Dy()))
		defer op.Affine(f32.AffineId().Scale(f32.Point{}, f32.Pt(scale, scale))).Push(g.Ops).Pop()
		defer clip.Rect{Max: site.Rect.Max}.Push(g.Ops).Pop()
		r.iconImage.Add(g.Ops)
		paint.PaintOp{}.Add(g.Ops)
		return dims{Size: image.Pt(size, size)}
	}
}

// glow is blue at the edges of the page, and fades inwards.
func glow(g gtx, size image.Point, strength float64) {
	for _, layer := range []struct {
		depth unit.Dp
		alpha float64
	}{{80, 0.2}, {36, 0.3}, {12, 0.4}} {
		depth := g.Dp(layer.depth)
		from, to := faded(blue, uint8(255*strength*layer.alpha)), faded(blue, 0)
		w, h, d := float32(size.X), float32(size.Y), float32(depth)
		edge := func(area image.Rectangle, start, end f32.Point) {
			defer clip.Rect(area).Push(g.Ops).Pop()
			paint.LinearGradientOp{Stop1: start, Color1: from, Stop2: end, Color2: to}.Add(g.Ops)
			paint.PaintOp{}.Add(g.Ops)
		}
		edge(image.Rect(0, 0, size.X, depth), f32.Pt(0, 0), f32.Pt(0, d))
		edge(image.Rect(0, size.Y-depth, size.X, size.Y), f32.Pt(0, h), f32.Pt(0, h-d))
		edge(image.Rect(0, 0, depth, size.Y), f32.Pt(0, 0), f32.Pt(d, 0))
		edge(image.Rect(size.X-depth, 0, size.X, size.Y), f32.Pt(w, 0), f32.Pt(w-d, 0))
	}
}

func shorten(s string, most int) string {
	if words := []rune(s); len(words) > most {
		return strings.TrimSpace(string(words[:most-1])) + "…"
	}
	return s
}
