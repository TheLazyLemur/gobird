package main

import (
	"errors"
	"image"
	"image/color"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	gio "gioui.org/app"
	"gioui.org/f32"
	"gioui.org/font"
	gioclip "gioui.org/io/clipboard"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/transfer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// In units that do not depend on the density of the screen.
const (
	sideWidth     = 200
	tabHeight     = 36
	addressHeight = 44
	topHeight     = tabHeight + addressHeight
)

var (
	ink       = rgb(0x1f2328)
	faint     = rgb(0x6b7280)
	sideColor = rgb(0xeceef1)
	strip     = rgb(0xdfe2e7)
	paper     = rgb(0xffffff)
	blue      = rgb(0x1e78ff)
	green     = rgb(0x2e9e4f)
	red       = rgb(0xc62828)
)

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 255}
}

type (
	gtx  = layout.Context
	dims = layout.Dimensions
)

// row is the part of a Space or a tab in our interface.
type row struct{ open, close widget.Clickable }

type window struct {
	gio.Window
	theme   *material.Theme
	app     *app
	page    page
	overlay overlay

	rows                   map[any]*row
	give, addTab, addSpace widget.Clickable
	back, forward, reload  widget.Clickable
	address                widget.Editor
	addressOf              *view
	addressURL             string
	dialog                 *spaceDialog
	frame                  *image.RGBA
	frameImage             paint.ImageOp
	sized                  [2]int
	scale                  float32
	title                  string
	focusPage              bool // once it takes input again
	focusAddress           bool // at the next frame, as the dialog keeps it from taking the focus

	mu       sync.Mutex
	problem  string
	warning  string         // to stay
	clipText *string        // to put on the clipboard
	readers  []func(string) // waiting for its text
	asked    bool
}

func newWindow() *window {
	w := &window{theme: material.NewTheme(), rows: map[any]*row{}, page: page{notch: 100}}
	w.theme.Fg, w.theme.ContrastBg, w.theme.TextSize = ink, blue, 14
	w.address.SingleLine, w.address.Submit = true, true
	w.Option(gio.Title("gobird"), gio.Size(1380, 856))
	return w
}

// read and write are the clipboard for the engines. Only a frame can reach the desktop's, so they leave it to the next.
func (w *window) read(answer func(string)) {
	w.mu.Lock()
	w.readers = append(w.readers, answer)
	w.mu.Unlock()
	w.Invalidate()
}

func (w *window) write(s string) {
	w.mu.Lock()
	w.clipText = &s
	w.mu.Unlock()
	w.Invalidate()
}

// do runs what may wait for an engine, which drawing must not.
func (w *window) do(action func() error) {
	go func() {
		err := action()
		w.mu.Lock()
		w.problem = ""
		if err != nil {
			w.problem = err.Error()
		}
		w.mu.Unlock()
		w.Invalidate()
	}()
}

// run shows the window until it closes. ready is called once the size of the pages is known.
func (w *window) run(a *app, ready func() error) error {
	w.app = a
	go func() {
		for range a.changed {
			a.mu.Lock()
			problem := a.problem
			a.problem = ""
			a.mu.Unlock()
			if problem != "" {
				w.do(func() error { return errors.New(problem) })
			}
			w.Invalidate()
		}
	}()
	var ops op.Ops
	started := false
	for {
		switch e := w.Event().(type) {
		case gio.DestroyEvent:
			return e.Err
		case gio.X11ViewEvent:
			w.page.notch = 20 // 10 as the button goes down, and again as it comes up
		case gio.ConfigEvent:
			a.focus(e.Config.Focused)
		case gio.FrameEvent:
			g := gio.NewContext(&ops, e)
			w.syncClipboard(g)
			w.layout(g)
			e.Frame(g.Ops)
			if !started {
				started = true
				w.do(ready)
			}
		}
	}
}

func (w *window) syncClipboard(g gtx) {
	event.Op(g.Ops, &w.readers)
	for {
		e, ok := g.Event(transfer.TargetFilter{Target: &w.readers, Type: "application/text"})
		if !ok {
			break
		}
		if data, ok := e.(transfer.DataEvent); ok {
			content := data.Open()
			bytes, _ := io.ReadAll(content)
			content.Close()
			w.mu.Lock()
			readers := w.readers
			w.readers, w.asked = nil, false
			w.mu.Unlock()
			for _, answer := range readers {
				answer(string(bytes))
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.clipText != nil {
		g.Execute(gioclip.WriteCmd{Type: "application/text", Data: io.NopCloser(strings.NewReader(*w.clipText))})
		w.clipText = nil
	}
	if len(w.readers) > 0 && !w.asked {
		w.asked = true
		g.Execute(gioclip.ReadCmd{Tag: &w.readers})
	}
}

func (w *window) row(of any) *row {
	if w.rows[of] == nil {
		w.rows[of] = &row{}
	}
	return w.rows[of]
}

func (w *window) layout(g gtx) {
	size := g.Constraints.Max
	paint.Fill(g.Ops, paper)
	side, top := g.Dp(sideWidth), g.Dp(topHeight)
	if pageSize := [2]int{size.X - side, size.Y - top}; (pageSize != w.sized || g.Metric.PxPerDp != w.scale) && pageSize[0] > 0 && pageSize[1] > 0 {
		w.sized, w.scale = pageSize, g.Metric.PxPerDp
		w.app.resize(pageSize[0], pageSize[1], float64(w.scale))
	}
	s := w.app.shownSpace()
	if s == nil {
		layout.Center.Layout(g, material.Body1(w.theme, "Starting Ladybird…").Layout)
		return
	}
	for {
		e, ok := g.Event(key.Filter{Name: key.NameF8})
		if !ok {
			break
		}
		if e.(key.Event).State == key.Press {
			s.toggle()
		}
	}
	if title := s.tab().title() + " – gobird"; title != w.title {
		w.title = title
		w.Option(gio.Title(title))
	}
	at := func(x, y, width, height int, content layout.Widget) {
		defer op.Offset(image.Pt(x, y)).Push(g.Ops).Pop()
		inner := g
		inner.Constraints = layout.Exact(image.Pt(width, height))
		if w.dialog != nil {
			inner = inner.Disabled()
		}
		content(inner)
	}
	at(0, 0, side, size.Y, func(g gtx) dims { return w.layoutSide(g, s) })
	at(side, 0, size.X-side, g.Dp(tabHeight), func(g gtx) dims { return w.layoutTabs(g, s) })
	at(side, g.Dp(tabHeight), size.X-side, g.Dp(addressHeight), func(g gtx) dims { return w.layoutAddress(g, s) })
	at(side, top, size.X-side, size.Y-top, func(g gtx) dims { return w.layoutPage(g, s) })
	if w.dialog != nil {
		w.layoutDialog(g)
	} else if w.focusAddress {
		w.focusAddress = false
		g.Execute(key.FocusCmd{Tag: &w.address})
	}
}

func fill(g gtx, c color.NRGBA) dims {
	defer clip.Rect{Max: g.Constraints.Min}.Push(g.Ops).Pop()
	paint.Fill(g.Ops, c)
	return dims{Size: g.Constraints.Min}
}

func (w *window) label(size unit.Sp, c color.NRGBA, s string) layout.Widget {
	l := material.Label(w.theme, size, s)
	l.Color, l.MaxLines = c, 1
	return l.Layout
}

func (w *window) button(click *widget.Clickable, c color.NRGBA, s string) layout.Widget {
	b := material.Button(w.theme, click, s)
	b.Background, b.TextSize, b.Inset = c, 13, layout.UniformInset(8)
	return b.Layout
}

// quiet is a button that is only its text.
func (w *window) quiet(click *widget.Clickable, s string) layout.Widget {
	return func(g gtx) dims {
		g.Constraints.Min = image.Point{}
		return material.Clickable(g, click, func(g gtx) dims {
			return layout.UniformInset(6).Layout(g, w.label(14, faint, s))
		})
	}
}

func dot(c color.NRGBA) layout.Widget {
	return func(g gtx) dims {
		d := g.Dp(8)
		defer clip.Ellipse{Max: image.Pt(d, d)}.Push(g.Ops).Pop()
		paint.Fill(g.Ops, c)
		return dims{Size: image.Pt(d, d)}
	}
}

func (w *window) layoutSide(g gtx, shown *space) dims {
	fill(g, sideColor)
	if w.addSpace.Clicked(g) {
		w.openDialog(g, shown.profile)
	}
	if w.give.Clicked(g) {
		shown.toggle()
	}
	children := []layout.FlexChild{layout.Rigid(func(g gtx) dims {
		return layout.Inset{Left: 14, Top: 12, Bottom: 6}.Layout(g, w.label(11, faint, "SPACES"))
	})}
	for _, s := range w.app.list() {
		r := w.row(s)
		if r.close.Clicked(g) {
			w.do(func() error { return w.app.closeSpace(human, s) })
		} else if r.open.Clicked(g) {
			w.app.show(s)
		}
		children = append(children, layout.Rigid(func(g gtx) dims { return w.layoutSpace(g, s, r, s == shown) }))
	}
	children = append(children,
		layout.Rigid(func(g gtx) dims {
			return layout.Inset{Left: 8, Top: 4}.Layout(g, w.quiet(&w.addSpace, "+  New Space"))
		}),
		layout.Flexed(1, func(g gtx) dims { return dims{Size: g.Constraints.Min} }),
		layout.Rigid(func(g gtx) dims { return w.layoutDownloads(g, shown) }),
		layout.Rigid(func(g gtx) dims {
			text, c := "Give to agent  (F8)", green
			if shown.who() == agent {
				text, c = "Take control  (F8)", blue
			}
			return layout.UniformInset(10).Layout(g, w.button(&w.give, c, text))
		}))
	return layout.Flex{Axis: layout.Vertical}.Layout(g, children...)
}

func (w *window) layoutSpace(g gtx, s *space, r *row, shown bool) dims {
	background, c := sideColor, green
	if shown {
		background = paper
	}
	if s.who() == agent {
		c = blue
	}
	return layout.Background{}.Layout(g, func(g gtx) dims { return fill(g, background) }, func(g gtx) dims {
		return layout.Flex{Alignment: layout.Middle}.Layout(g,
			layout.Flexed(1, func(g gtx) dims {
				return material.Clickable(g, &r.open, func(g gtx) dims {
					return layout.Inset{Left: 14, Top: 8, Bottom: 8}.Layout(g, func(g gtx) dims {
						return layout.Flex{Alignment: layout.Middle}.Layout(g,
							layout.Rigid(dot(c)),
							layout.Rigid(layout.Spacer{Width: 10}.Layout),
							layout.Flexed(1, func(g gtx) dims {
								return layout.Flex{Axis: layout.Vertical}.Layout(g,
									layout.Rigid(w.label(14, ink, s.name)),
									layout.Rigid(w.label(11, faint, s.profile+" · "+s.who().String())))
							}))
					})
				})
			}),
			layout.Rigid(w.quiet(&r.close, "×")))
	})
}

func (w *window) layoutTabs(g gtx, s *space) dims {
	fill(g, strip)
	if w.addTab.Clicked(g) {
		w.do(func() error { return s.newTab(human, "about:blank") })
		g.Execute(key.FocusCmd{Tag: &w.address})
	}
	tabs, current := s.list(), s.tab()
	width := min(g.Dp(210), (g.Constraints.Max.X-g.Dp(40))/len(tabs))
	var children []layout.FlexChild
	for i, v := range tabs {
		r := w.row(v)
		if r.close.Clicked(g) {
			w.do(func() error { return s.closeTab(human, i) })
		} else if r.open.Clicked(g) {
			w.do(func() error { return s.selectTab(human, i) })
		}
		children = append(children, layout.Rigid(func(g gtx) dims {
			g.Constraints = layout.Exact(image.Pt(width, g.Constraints.Max.Y))
			if v == current {
				fill(g, paper)
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(g,
				layout.Flexed(1, func(g gtx) dims {
					return material.Clickable(g, &r.open, func(g gtx) dims {
						title := v.title()
						if title == "" {
							title = "New tab"
						}
						return layout.Inset{Left: 12, Top: 9, Bottom: 9}.Layout(g, w.label(13, ink, title))
					})
				}),
				layout.Rigid(w.quiet(&r.close, "×")))
		}))
	}
	children = append(children, layout.Rigid(w.quiet(&w.addTab, "+")))
	return layout.Flex{Alignment: layout.Middle}.Layout(g, children...)
}

func (w *window) layoutAddress(g gtx, s *space) dims {
	v := s.tab()
	if url := v.url(); v != w.addressOf || url != w.addressURL {
		if url == "about:blank" {
			url = ""
		}
		if v != w.addressOf || !g.Focused(&w.address) || w.address.Text() == w.addressURL {
			w.address.SetText(url)
		}
		w.addressOf, w.addressURL = v, v.url()
	}
	w.address.ReadOnly = s.who() == agent
	for {
		e, ok := w.address.Update(g)
		if !ok {
			break
		}
		if submit, ok := e.(widget.SubmitEvent); ok && strings.TrimSpace(submit.Text) != "" {
			w.do(func() error { return s.load(human, strings.TrimSpace(submit.Text)) })
			g.Execute(key.FocusCmd{Tag: &w.page})
		}
	}
	traverse := func(delta int) {
		w.do(func() error { return s.as(human, func(v *view) error { return v.traverse(delta) }) })
	}
	if w.back.Clicked(g) {
		traverse(-1)
	}
	if w.forward.Clicked(g) {
		traverse(1)
	}
	if w.reload.Clicked(g) {
		w.do(func() error { return s.as(human, (*view).reload) })
	}
	w.mu.Lock()
	problem := w.problem
	w.mu.Unlock()
	if problem == "" {
		problem = w.warning
	}
	if len(problem) > 110 { // the log has all of it
		problem = strings.ToValidUTF8(problem[:110], "") + "…"
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(g,
		layout.Rigid(w.quiet(&w.back, "←")),
		layout.Rigid(w.quiet(&w.forward, "→")),
		layout.Rigid(w.quiet(&w.reload, "↻")),
		layout.Flexed(1, func(g gtx) dims {
			return layout.UniformInset(6).Layout(g, func(g gtx) dims { return w.field(g, &w.address, "Address") })
		}),
		layout.Rigid(func(g gtx) dims { return w.layoutFind(g, s) }),
		layout.Rigid(func(g gtx) dims {
			if problem == "" {
				return dims{}
			}
			return layout.Inset{Right: 12}.Layout(g, w.label(13, red, problem))
		}))
}

func (w *window) field(g gtx, editor *widget.Editor, hint string) dims {
	return layout.Background{}.Layout(g, func(g gtx) dims {
		c := sideColor
		if g.Focused(editor) {
			c = rgb(0xdbe8ff)
		}
		defer clip.UniformRRect(image.Rectangle{Max: g.Constraints.Min}, g.Dp(6)).Push(g.Ops).Pop()
		paint.Fill(g.Ops, c)
		return dims{Size: g.Constraints.Min}
	}, func(g gtx) dims {
		return layout.Inset{Left: 10, Right: 10, Top: 7, Bottom: 7}.Layout(g, func(g gtx) dims {
			g.Constraints.Min.X = g.Constraints.Max.X
			return material.Editor(w.theme, editor, hint).Layout(g)
		})
	})
}

func (w *window) layoutPage(g gtx, s *space) dims {
	size := g.Constraints.Max
	defer clip.Rect{Max: size}.Push(g.Ops).Pop()
	v := s.tab()
	if frame := v.frame(); frame != nil {
		if frame != w.frame {
			w.frame, w.frameImage = frame, paint.NewImageOp(frame)
			w.frameImage.Filter = paint.FilterNearest
		}
		w.frameImage.Add(g.Ops)
		area := clip.Rect{Max: frame.Rect.Max}.Push(g.Ops)
		paint.PaintOp{}.Add(g.Ops)
		area.Pop()
	}
	if s.who() == agent || len(v.pending()) == 0 { // or else what the person does is for the question
		w.page.update(g, w, s)
		if w.focusPage {
			w.focusPage = false
			g.Execute(key.FocusCmd{Tag: &w.page})
		}
	}
	w.page.cursor(v).Add(g.Ops)
	event.Op(g.Ops, &w.page)
	if s.who() == agent {
		phase := float64(g.Now.UnixMilli()%2000) / 2000
		vignette(g, size, 0.55+0.35*math.Sin(2*math.Pi*phase))
		g.Execute(op.InvalidateCmd{At: g.Now.Add(50 * time.Millisecond)})
	}
	w.layoutOverlay(g, s, size)
	return dims{Size: size}
}

// vignette is blue at each edge, and fades inwards.
func vignette(g gtx, size image.Point, strength float64) {
	depth := g.Dp(36)
	from, to := blue, blue
	from.A, to.A = uint8(255*strength), 0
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

// spaceDialog asks for the name and the profile of a new Space.
type spaceDialog struct {
	name, other    widget.Editor
	profile        widget.Enum
	profiles       []string
	list           widget.List
	create, cancel widget.Clickable
	scrim          int
}

const newProfile = "\x00new"

func (w *window) openDialog(g gtx, profile string) {
	d := &spaceDialog{profiles: w.app.profiles()}
	d.name.SingleLine, d.name.Submit, d.other.SingleLine, d.other.Submit = true, true, true, true
	d.list.Axis = layout.Vertical
	d.profile.Value = profile
	w.dialog = d
	g.Execute(key.FocusCmd{Tag: &d.name})
}

func (w *window) layoutDialog(g gtx) {
	d := w.dialog
	create := d.create.Clicked(g)
	for _, editor := range []*widget.Editor{&d.name, &d.other} {
		for {
			e, ok := editor.Update(g)
			if !ok {
				break
			}
			if _, ok := e.(widget.SubmitEvent); ok {
				create = true
			}
			if _, ok := e.(widget.ChangeEvent); ok && editor == &d.other {
				d.profile.Value = newProfile
			}
		}
	}
	if d.profile.Update(g) { // so that Enter still creates the Space
		next := &d.name
		if d.profile.Value == newProfile {
			next = &d.other
		}
		g.Execute(key.FocusCmd{Tag: next})
	}
	_, escaped := g.Event(key.Filter{Name: key.NameEscape})
	if create {
		name, profile := strings.TrimSpace(d.name.Text()), d.profile.Value
		if profile == newProfile {
			profile = strings.TrimSpace(d.other.Text())
		}
		w.do(func() error {
			s, err := w.app.newSpace(name, profile, human, "about:blank")
			if err == nil {
				w.app.show(s)
			}
			return err
		})
	}
	if create || escaped || d.cancel.Clicked(g) {
		w.dialog, w.focusAddress = nil, true
		g.Execute(op.InvalidateCmd{})
		return
	}

	defer clip.Rect{Max: g.Constraints.Max}.Push(g.Ops).Pop()
	paint.Fill(g.Ops, color.NRGBA{A: 90})
	event.Op(g.Ops, &d.scrim)
	layout.Center.Layout(g, func(g gtx) dims {
		g.Constraints = layout.Constraints{Min: image.Pt(g.Dp(360), 0), Max: image.Pt(g.Dp(360), g.Constraints.Max.Y)}
		return layout.Background{}.Layout(g, func(g gtx) dims {
			defer clip.UniformRRect(image.Rectangle{Max: g.Constraints.Min}, g.Dp(10)).Push(g.Ops).Pop()
			paint.Fill(g.Ops, paper)
			return dims{Size: g.Constraints.Min}
		}, func(g gtx) dims {
			return layout.UniformInset(20).Layout(g, func(g gtx) dims { return w.layoutDialogFields(g, d) })
		})
	})
}

func (w *window) layoutDialogFields(g gtx, d *spaceDialog) dims {
	gap := layout.Rigid(layout.Spacer{Height: 12}.Layout)
	title := material.Label(w.theme, 18, "New Space")
	title.Font.Weight = font.Bold
	return layout.Flex{Axis: layout.Vertical}.Layout(g,
		layout.Rigid(title.Layout), gap,
		layout.Rigid(func(g gtx) dims { return w.field(g, &d.name, "Name") }), gap,
		layout.Rigid(w.label(12, faint, "Profile, which holds the logins")),
		layout.Rigid(func(g gtx) dims {
			g.Constraints.Max.Y = min(g.Constraints.Max.Y, g.Dp(240))
			return material.List(w.theme, &d.list).Layout(g, len(d.profiles), func(g gtx, i int) dims {
				return material.RadioButton(w.theme, &d.profile, d.profiles[i], d.profiles[i]).Layout(g)
			})
		}),
		layout.Rigid(func(g gtx) dims {
			return layout.Flex{Alignment: layout.Middle}.Layout(g,
				layout.Rigid(material.RadioButton(w.theme, &d.profile, newProfile, "New: ").Layout),
				layout.Flexed(1, func(g gtx) dims { return w.field(g, &d.other, "profile name") }))
		}), gap,
		layout.Rigid(func(g gtx) dims {
			return layout.Flex{Spacing: layout.SpaceStart}.Layout(g,
				layout.Rigid(w.button(&d.cancel, faint, "Cancel")),
				layout.Rigid(layout.Spacer{Width: 8}.Layout),
				layout.Rigid(w.button(&d.create, blue, "Create")))
		}))
}
