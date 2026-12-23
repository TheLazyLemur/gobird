package main

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// overlay is what lies over the page: the sign that the agent works, and what the page asks the human.
type overlay struct {
	take    widget.Clickable
	refused time.Time // when the human last clicked in vain

	of           *ask
	first, other widget.Editor
	ok, cancel   widget.Clickable
	choices      []widget.Clickable
	list         widget.List
	folder       string // that a file is picked from
	files        []os.DirEntry
	scrim        int

	finding, focusFind bool
	find               widget.Editor
	next, back, finish widget.Clickable
}

func (w *window) layoutOverlay(g gtx, s *space, size image.Point) {
	o := &w.overlay
	if s.who() == agent {
		w.layoutAgentBar(g, s, size)
		return
	}
	asks := s.tab().pending()
	if len(asks) == 0 {
		o.of = nil
		return
	}
	q := asks[0]
	if q != o.of {
		o.open(g, q)
	}
	switch q.kind {
	case "menu":
		w.layoutMenu(g, s, q, size)
	case "dropdown":
		w.layoutDropdown(g, s, q, size)
	default:
		w.layoutCard(g, s, q)
	}
}

func (o *overlay) open(g gtx, q *ask) {
	o.of = q
	o.first.SetText(q.value)
	o.first.SetCaret(o.first.Len(), 0)
	o.other.SetText("")
	o.first.SingleLine, o.first.Submit, o.other.SingleLine, o.other.Submit = true, true, true, true
	o.other.Mask = '•'
	o.list.Axis = layout.Vertical
	o.list.Position = layout.Position{}
	switch q.kind {
	case "prompt", "sign-in", "colour", "date", "file":
		g.Execute(key.FocusCmd{Tag: &o.first})
	default:
		g.Execute(key.FocusCmd{})
	}
	if q.kind == "file" {
		if o.folder == "" {
			o.folder, _ = os.UserHomeDir()
		}
		o.enter(o.folder)
	}
}

func (o *overlay) enter(folder string) {
	files, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	o.folder = folder
	o.files = slices.DeleteFunc(files, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), ".") })
	o.list.Position = layout.Position{}
	o.first.SetText(folder + "/")
	o.first.SetCaret(o.first.Len(), o.first.Len())
}

func (o *overlay) buttons(n int) []widget.Clickable {
	for len(o.choices) < n {
		o.choices = append(o.choices, widget.Clickable{})
	}
	return o.choices[:n]
}

// answer is for the human, and gives the page the keyboard back.
func (w *window) answer(g gtx, s *space, q *ask, a answer) {
	w.do(func() error { return s.answer(human, q, a) })
	w.focusPage = true
}

func (w *window) layoutAgentBar(g gtx, s *space, size image.Point) {
	o := &w.overlay
	if o.take.Clicked(g) {
		s.give(human, "")
	}
	s.mu.Lock()
	text := s.name
	if s.doing != "" {
		text = s.doing
	}
	s.mu.Unlock()
	background := night
	if since := g.Now.Sub(o.refused); since < 1200*time.Millisecond && since/(150*time.Millisecond)%2 == 0 {
		background = red
	}
	at(g, size, func(b dims) image.Point { return image.Pt((size.X-b.Size.X)/2, size.Y-b.Size.Y-g.Dp(20)) }, func(g gtx) dims {
		return layout.Background{}.Layout(g, func(g gtx) dims { return rounded(g, background, 16) }, func(g gtx) dims {
			return layout.Inset{Left: 16, Right: 10, Top: 9, Bottom: 9}.Layout(g, func(g gtx) dims {
				return layout.Flex{Alignment: layout.Middle}.Layout(g,
					layout.Rigid(picture(iconPointer, 20, paper)), gap(12),
					layout.Rigid(func(g gtx) dims {
						return layout.Flex{Axis: layout.Vertical}.Layout(g,
							layout.Rigid(w.strong(13, paper, shorten(text, 60))),
							layout.Rigid(w.label(12, faded(paper, 170), "Agent is in control")))
					}), gap(20),
					layout.Rigid(w.pill(&o.take, rgb(0x46484e), paper, "Take over")))
			})
		})
	})
}

// at puts something where place says, once its size is known. Clicks do not go through it.
func at(g gtx, size image.Point, place func(dims) image.Point, content layout.Widget) {
	g.Constraints = layout.Constraints{Max: size}
	macro := op.Record(g.Ops)
	d := content(g)
	call := macro.Stop()
	defer op.Offset(place(d)).Push(g.Ops).Pop()
	defer clip.Rect{Max: d.Size}.Push(g.Ops).Pop()
	pointer.CursorDefault.Add(g.Ops)
	call.Add(g.Ops)
}

// dismissed takes the clicks beside something, and Escape.
func (w *window) dismissed(g gtx) bool {
	tag := &w.overlay.scrim
	area := clip.Rect{Max: g.Constraints.Max}.Push(g.Ops)
	event.Op(g.Ops, tag)
	area.Pop()
	dismissed := false
	for {
		e, ok := g.Event(pointer.Filter{Target: tag, Kinds: pointer.Press | pointer.Scroll, ScrollY: pointer.ScrollRange{Min: -1, Max: 1}},
			key.Filter{Name: key.NameEscape})
		if !ok {
			return dismissed
		}
		switch e := e.(type) {
		case pointer.Event:
			dismissed = dismissed || e.Kind == pointer.Press
		case key.Event:
			dismissed = dismissed || e.State == key.Press
		}
	}
}

// choices draws a list to click in, near a point.
func (w *window) layoutChoices(g gtx, size, near image.Point, width int, options []option, chosen func(int)) {
	o := &w.overlay
	buttons := o.buttons(len(options))
	for i := range buttons {
		if buttons[i].Clicked(g) && !options[i].heading && !options[i].disabled {
			chosen(i)
			return
		}
	}
	place := func(d dims) image.Point {
		return image.Pt(max(0, min(near.X, size.X-d.Size.X)), max(0, min(near.Y, size.Y-d.Size.Y)))
	}
	at(g, size, place, func(g gtx) dims {
		g.Constraints = layout.Constraints{Min: image.Pt(max(width, g.Dp(190)), 0), Max: image.Pt(max(width, g.Dp(190)), min(size.Y, g.Dp(380)))}
		return layout.Background{}.Layout(g, func(g gtx) dims {
			rounded(g, paper, 10)
			outline(g, g.Constraints.Min, line, 10)
			return dims{Size: g.Constraints.Min}
		}, func(g gtx) dims {
			return layout.UniformInset(4).Layout(g, func(g gtx) dims {
				return material.List(w.theme, &o.list).Layout(g, len(options), func(g gtx, i int) dims {
					c, text := ink, options[i].label
					if options[i].heading || options[i].disabled {
						c = faint
					}
					return tap(g, &buttons[i], none, 7, func(g gtx) dims {
						g.Constraints.Min.X = g.Constraints.Max.X
						return layout.Inset{Left: 10, Right: 10, Top: 7, Bottom: 7}.Layout(g, func(g gtx) dims {
							return layout.Flex{Alignment: layout.Middle}.Layout(g,
								layout.Flexed(1, w.label(13, c, text)),
								layout.Rigid(func(g gtx) dims {
									if !options[i].selected {
										return dims{}
									}
									return picture(iconCheck, 15, blue)(g)
								}))
						})
					})
				})
			})
		})
	})
}

func (w *window) layoutDropdown(g gtx, s *space, q *ask, size image.Point) {
	if w.dismissed(g) {
		w.answer(g, s, q, answer{})
		return
	}
	near := image.Pt(q.at[0], q.at[1]+q.at[3])
	w.layoutChoices(g, size, near, q.at[2], q.options, func(i int) {
		w.answer(g, s, q, answer{yes: true, id: q.options[i].id})
	})
}

func (w *window) layoutMenu(g gtx, s *space, q *ask, size image.Point) {
	if w.dismissed(g) {
		w.answer(g, s, q, answer{})
		return
	}
	type item struct {
		label string
		act   func(*view) error
	}
	items := []item{}
	if q.value != "" {
		items = append(items, item{"Open link in a new tab", nil},
			item{"Copy link address", func(*view) error { w.write(q.value); return nil }})
	}
	if q.message != "" {
		items = append(items, item{"Copy", (*view).copy})
	}
	if q.editable {
		items = append(items, item{"Cut", (*view).cut}, item{"Paste", (*view).paste}, item{"Select all", (*view).selectAll})
	}
	items = append(items, item{"Back", func(v *view) error { return v.traverse(-1) }},
		item{"Forward", func(v *view) error { return v.traverse(1) }}, item{"Reload", (*view).reload})
	options := make([]option, len(items))
	for i := range items {
		options[i].label = items[i].label
	}
	w.layoutChoices(g, size, image.Pt(q.at[0], q.at[1]), 0, options, func(i int) {
		w.answer(g, s, q, answer{})
		w.do(func() error {
			if items[i].act == nil {
				return s.newTab(human, q.value)
			}
			return s.as(human, items[i].act)
		})
	})
}

// layoutCard is a question in the middle of the page.
func (w *window) layoutCard(g gtx, s *space, q *ask) {
	o := &w.overlay
	yes := o.ok.Clicked(g)
	for _, editor := range []*widget.Editor{&o.first, &o.other} {
		for {
			e, ok := editor.Update(g)
			if !ok {
				break
			}
			_, submitted := e.(widget.SubmitEvent)
			yes = yes || submitted
		}
	}
	for { // for cards that have no field, as those take it themselves
		e, ok := g.Event(key.Filter{Name: key.NameReturn}, key.Filter{Name: key.NameEnter})
		if !ok {
			break
		}
		k, pressed := e.(key.Event)
		yes = yes || pressed && k.State == key.Press && q.kind != "permission"
	}
	_, escaped := g.Event(key.Filter{Name: key.NameEscape})
	text := o.first.Text()
	if yes && q.kind == "file" {
		if info, err := os.Stat(text); err == nil && info.IsDir() {
			o.enter(filepath.Clean(text))
			yes = false
		}
	}
	if yes {
		w.answer(g, s, q, answer{yes: true, text: text, other: o.other.Text(), files: []string{text}})
		return
	}
	if escaped || o.cancel.Clicked(g) {
		w.answer(g, s, q, answer{})
		return
	}

	area := clip.Rect{Max: g.Constraints.Max}.Push(g.Ops)
	paint.Fill(g.Ops, color.NRGBA{A: 70})
	event.Op(g.Ops, &o.scrim)
	area.Pop()
	title, ok, cancel := q.message, "OK", "Cancel"
	switch q.kind {
	case "alert":
		cancel = ""
	case "leave":
		ok, cancel = "Leave", "Stay"
	case "paste":
		ok, cancel = "Allow", "Refuse"
	case "permission":
		title, ok, cancel = fmt.Sprintf("Let %s use your %s?", siteOf(s.tab().url()), q.message), "Allow", "Refuse"
		if q.message == "notifications" {
			title = fmt.Sprintf("Let %s send you notifications?", siteOf(s.tab().url()))
		}
	case "sign-in":
		title, ok = "Sign in to "+q.message, "Sign in"
	case "colour":
		title = "Choose a colour, such as #1e78ff"
	case "date":
		title = "Enter a " + strings.ToLower(cmpOr(q.message, "date"))
	case "file":
		title, ok = "Choose a file", "Choose"
	}
	gap := gap(14)
	rows := []layout.FlexChild{layout.Rigid(func(g gtx) dims {
		l := material.Label(w.theme, 15, title)
		l.Font.Weight = font.Medium
		l.MaxLines = 12
		return l.Layout(g)
	}), gap}
	if slices.Contains([]string{"prompt", "sign-in", "colour", "date", "file"}, q.kind) {
		hint := map[string]string{"sign-in": "User name", "file": "Path"}[q.kind]
		rows = append(rows, layout.Rigid(func(g gtx) dims { return w.field(g, &o.first, hint) }), gap)
	}
	if q.kind == "sign-in" {
		rows = append(rows, layout.Rigid(func(g gtx) dims { return w.field(g, &o.other, "Password") }), gap)
	}
	if q.kind == "file" {
		rows = append(rows, layout.Rigid(w.layoutFiles), gap)
	}
	rows = append(rows, layout.Rigid(func(g gtx) dims {
		buttons := []layout.FlexChild{}
		if cancel != "" {
			buttons = append(buttons, layout.Rigid(w.button(&o.cancel, false, cancel)), layout.Rigid(layout.Spacer{Width: 8}.Layout))
		}
		return layout.Flex{Spacing: layout.SpaceStart}.Layout(g, append(buttons, layout.Rigid(w.button(&o.ok, true, ok)))...)
	}))
	layout.Center.Layout(g, func(g gtx) dims {
		g.Constraints = layout.Constraints{Min: image.Pt(g.Dp(400), 0), Max: image.Pt(g.Dp(400), g.Constraints.Max.Y)}
		return layout.Background{}.Layout(g, func(g gtx) dims { return floating(g, paper, 18) }, func(g gtx) dims {
			return layout.UniformInset(24).Layout(g, func(g gtx) dims { return layout.Flex{Axis: layout.Vertical}.Layout(g, rows...) })
		})
	})
}

func siteOf(url string) string {
	_, rest, _ := strings.Cut(url, "://")
	site, _, _ := strings.Cut(rest, "/")
	return site
}

func cmpOr(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

func (w *window) layoutFiles(g gtx) dims {
	o := &w.overlay
	buttons := o.buttons(len(o.files) + 1)
	for i := range buttons {
		if !buttons[i].Clicked(g) {
			continue
		}
		if i == 0 {
			o.enter(filepath.Dir(o.folder))
		} else if path := filepath.Join(o.folder, o.files[i-1].Name()); o.files[i-1].IsDir() {
			o.enter(path)
		} else {
			o.first.SetText(path)
		}
		g.Execute(op.InvalidateCmd{})
		return dims{}
	}
	g.Constraints.Max.Y = min(g.Constraints.Max.Y, g.Dp(260))
	return material.List(w.theme, &o.list).Layout(g, len(buttons), func(g gtx, i int) dims {
		name, kind := "..", iconFolder
		if i > 0 {
			if name = o.files[i-1].Name(); !o.files[i-1].IsDir() {
				kind = iconFile
			}
		}
		return tap(g, &buttons[i], none, 7, func(g gtx) dims {
			g.Constraints.Min.X = g.Constraints.Max.X
			return layout.UniformInset(6).Layout(g, func(g gtx) dims {
				return layout.Flex{Alignment: layout.Middle}.Layout(g,
					layout.Rigid(picture(kind, 16, faint)), gap(8), layout.Rigid(w.label(13, ink, name)))
			})
		})
	})
}

func (w *window) openFind(g gtx) {
	w.overlay.finding, w.overlay.find.SingleLine, w.overlay.find.Submit = true, true, true
	w.overlay.find.SetCaret(w.overlay.find.Len(), 0)
	w.overlay.focusFind = true
	g.Execute(op.InvalidateCmd{}) // as its row is drawn already
}

// layoutFind is at the end of the row of the address.
func (w *window) layoutFind(g gtx, s *space) dims {
	o := &w.overlay
	if !o.finding {
		return dims{}
	}
	if o.focusFind {
		o.focusFind = false
		g.Execute(key.FocusCmd{Tag: &o.find})
	}
	v := s.tab()
	on := func(back bool) { w.do(func() error { return v.searchOn(back) }) }
	for {
		e, ok := o.find.Update(g)
		if !ok {
			break
		}
		switch e.(type) {
		case widget.ChangeEvent:
			words := o.find.Text()
			w.do(func() error { return v.search(words) })
		case widget.SubmitEvent:
			on(false)
		}
	}
	if o.next.Clicked(g) {
		on(false)
	}
	if o.back.Clicked(g) {
		on(true)
	}
	_, escaped := g.Event(key.Filter{Focus: &o.find, Name: key.NameEscape})
	if escaped || o.finish.Clicked(g) {
		o.finding = false
		w.do(func() error { return v.search("") })
		g.Execute(key.FocusCmd{Tag: &w.page})
	}
	found := v.matches()
	return layout.Flex{Alignment: layout.Middle}.Layout(g, gap(8),
		layout.Rigid(func(g gtx) dims {
			g.Constraints.Max.X = g.Dp(200)
			return w.field(g, &o.find, "Find in page")
		}),
		layout.Rigid(func(g gtx) dims {
			return layout.UniformInset(6).Layout(g, w.label(12, faint, fmt.Sprintf("%d/%d", found[0], found[1])))
		}),
		layout.Rigid(quiet(&o.back, iconUp, 18, faint)), layout.Rigid(quiet(&o.next, iconDown, 18, faint)), layout.Rigid(quiet(&o.finish, iconClose, 16, faint)))
}

// layoutDownloads lists the last few, in the column of Spaces.
func (w *window) layoutDownloads(g gtx, s *space) dims {
	downloads := s.hub.downloadList()
	if len(downloads) == 0 {
		return dims{}
	}
	rows := []layout.FlexChild{layout.Rigid(func(g gtx) dims {
		return layout.Inset{Left: 10, Bottom: 4}.Layout(g, w.strong(13, faint, "Downloads"))
	})}
	for _, d := range downloads[max(0, len(downloads)-4):] {
		c, text := ink, filepath.Base(d.path)
		switch d.status {
		case 0, 1:
			c = blue
			if d.total > 0 {
				text = fmt.Sprintf("%d%%  %s", int(math.Round(100*float64(d.done)/float64(d.total))), text)
			}
		case 3, 4:
			c = red
		}
		rows = append(rows, layout.Rigid(func(g gtx) dims {
			return layout.Inset{Left: 10, Right: 8, Top: 4, Bottom: 4}.Layout(g, func(g gtx) dims {
				return layout.Flex{Alignment: layout.Middle}.Layout(g,
					layout.Rigid(picture(iconDownload, 14, c)), gap(8), layout.Flexed(1, w.label(12, c, text)))
			})
		}))
	}
	rows = append(rows, gap(12))
	return layout.Flex{Axis: layout.Vertical}.Layout(g, rows...)
}
