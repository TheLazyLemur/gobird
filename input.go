package main

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
)

// page turns what the person does over the page into input for the engine.
type page struct {
	buttons pointer.Buttons
	clicks  int
	pressed time.Duration
	at      [2]int
	notch   float64 // how far Gio says that a notch of the wheel scrolls
}

var gioKeys = map[key.Name]keyEvent{
	key.NameReturn: namedKeys["Enter"], key.NameEnter: namedKeys["Enter"], key.NameTab: namedKeys["Tab"],
	key.NameDeleteBackward: namedKeys["Backspace"], key.NameDeleteForward: namedKeys["Delete"], key.NameEscape: namedKeys["Escape"],
	key.NameHome: namedKeys["Home"], key.NameEnd: namedKeys["End"], key.NamePageUp: namedKeys["PageUp"], key.NamePageDown: namedKeys["PageDown"],
	key.NameLeftArrow: namedKeys["Left"], key.NameRightArrow: namedKeys["Right"], key.NameUpArrow: namedKeys["Up"], key.NameDownArrow: namedKeys["Down"],
	key.NameShift: named(0x10, 0), key.NameCtrl: named(0x11, 0), key.NameAlt: named(0x12, 0), key.NameSuper: named(0x92, 0),
	key.NameF1: named(0x70, 0), key.NameF2: named(0x71, 0), key.NameF3: named(0x72, 0), key.NameF4: named(0x73, 0),
	key.NameF5: named(0x74, 0), key.NameF6: named(0x75, 0), key.NameF7: named(0x76, 0), key.NameF9: named(0x78, 0),
	key.NameF10: named(0x79, 0), key.NameF11: named(0x7A, 0), key.NameF12: named(0x7B, 0),
}

func modifiersOf(m key.Modifiers) (out uint32) {
	for from, to := range map[key.Modifiers]uint32{key.ModShift: modShift, key.ModCtrl: modCtrl, key.ModAlt: modAlt, key.ModSuper: modSuper} {
		if m.Contain(from) {
			out |= to
		}
	}
	return out
}

func (p *page) filters() []event.Filter {
	const all = key.ModShift | key.ModCtrl | key.ModAlt | key.ModSuper
	scroll := pointer.ScrollRange{Min: math.MinInt32, Max: math.MaxInt32}
	filters := []event.Filter{
		key.FocusFilter{Target: p},
		key.Filter{Focus: p, Optional: all},
		pointer.Filter{Target: p, ScrollX: scroll, ScrollY: scroll,
			Kinds: pointer.Press | pointer.Release | pointer.Move | pointer.Drag | pointer.Scroll | pointer.Leave},
	}
	// Gio keeps these for moving the focus unless they are named.
	for _, name := range []key.Name{key.NameTab, key.NameLeftArrow, key.NameRightArrow, key.NameUpArrow, key.NameDownArrow} {
		filters = append(filters, key.Filter{Focus: p, Name: name, Optional: all})
	}
	return filters
}

func (p *page) update(g gtx, w *window, s *space) {
	filters := p.filters()
	for {
		e, ok := g.Event(filters...)
		if !ok {
			return
		}
		switch e := e.(type) {
		case pointer.Event:
			if e.Kind == pointer.Press {
				g.Execute(key.FocusCmd{Tag: p})
				if s.who() == agent {
					w.overlay.refused = g.Now
				}
			}
			p.mouse(s, e)
		case key.Event:
			p.key(g, w, s, e)
		case key.EditEvent: // the text of a key press, which follows its key.Event
			for _, char := range e.Text {
				k := keyFor(char)
				s.key(human, k)
				if k.key == 0 || utf8.RuneCountInString(e.Text) > 1 {
					k.up, k.char = true, 0 // no key release will follow
					s.key(human, k)
				}
			}
		}
	}
}

func (p *page) mouse(s *space, e pointer.Event) {
	x, y := int(e.Position.X), int(e.Position.Y)
	m := mouseEvent{x: x, y: y, buttons: buttonsOf(e.Buttons), modifiers: modifiersOf(e.Modifiers)}
	switch e.Kind {
	case pointer.Move, pointer.Drag:
		m.kind = mouseMove
	case pointer.Leave:
		m.kind = mouseLeave
	case pointer.Scroll:
		m.kind, m.notches, m.sideways = mouseWheel, float64(e.Scroll.Y)/p.notch, float64(e.Scroll.X)/p.notch
	case pointer.Press:
		m.kind, m.button = mouseDown, buttonsOf(e.Buttons&^p.buttons)
		if e.Time-p.pressed > 400*time.Millisecond || p.at != [2]int{x, y} {
			p.clicks = 0
		}
		p.clicks, p.pressed, p.at = p.clicks+1, e.Time, [2]int{x, y}
		m.clicks = p.clicks
	case pointer.Release:
		m.kind, m.button, m.clicks = mouseUp, buttonsOf(p.buttons&^e.Buttons), p.clicks
	default:
		return
	}
	p.buttons = e.Buttons
	s.mouse(human, m)
}

func buttonsOf(b pointer.Buttons) (out uint8) {
	for from, to := range map[pointer.Buttons]uint8{pointer.ButtonPrimary: 1, pointer.ButtonSecondary: 2, pointer.ButtonTertiary: 4,
		pointer.ButtonQuaternary: 8, pointer.ButtonQuinary: 16} {
		if b.Contain(from) {
			out |= to
		}
	}
	return out
}

func (p *page) key(g gtx, w *window, s *space, e key.Event) {
	down := e.State == key.Press
	if down && p.shortcut(g, w, s, e) {
		return
	}
	k, special := gioKeys[e.Name]
	if !special {
		char, size := utf8.DecodeRuneInString(string(e.Name))
		if e.Name == key.NameSpace {
			char, size = ' ', len(e.Name)
		}
		if size != len(e.Name) {
			return
		}
		k = keyFor(char)
		// Its text comes in an EditEvent, which sends the press.
		if down && !e.Modifiers.Contain(key.ModCtrl) && !e.Modifiers.Contain(key.ModAlt) && !e.Modifiers.Contain(key.ModSuper) {
			return
		}
		k.char = 0
	}
	k.modifiers = modifiersOf(e.Modifiers)
	if !down {
		k.up, k.char = true, 0
	}
	s.key(human, k)
}

func (p *page) shortcut(g gtx, w *window, s *space, e key.Event) bool {
	run := func(action func(*view) error) { w.do(func() error { return s.as(human, action) }) }
	if e.Modifiers.Contain(key.ModCtrl) {
		if step, ok := map[key.Name]int{"+": 1, "=": 1, "-": -1, "0": 0}[e.Name]; ok {
			run(func(v *view) error { return v.zoom(step) })
			return true
		}
	}
	switch e.Modifiers {
	case key.ModCtrl:
		switch e.Name {
		case "C":
			run((*view).copy)
		case "X":
			run((*view).cut)
		case "V":
			run((*view).paste)
		case "A":
			run((*view).selectAll)
		case "F":
			w.openFind(g)
		case "R":
			run((*view).reload)
		case "L":
			g.Execute(key.FocusCmd{Tag: &w.address})
			w.address.SetCaret(w.address.Len(), 0)
		case "N":
			w.openDialog(g, s.profile)
		case "T":
			w.do(func() error { return s.newTab(human, "about:blank") })
			g.Execute(key.FocusCmd{Tag: &w.address})
		case "W":
			w.do(func() error { return s.closeTab(human, slices.Index(s.list(), s.tab())) })
		default:
			return false
		}
		return true
	case key.ModAlt:
		switch spaces, n := w.app.list(), strings.Index("123456789", string(e.Name)); {
		case e.Name == key.NameLeftArrow:
			run(func(v *view) error { return v.traverse(-1) })
		case e.Name == key.NameRightArrow:
			run(func(v *view) error { return v.traverse(1) })
		case n >= 0 && n < len(spaces):
			w.app.show(spaces[n])
		default:
			return false
		}
		return true
	}
	return false
}

// Gfx::StandardCursor
var cursors = map[int]pointer.Cursor{
	1: pointer.CursorNone, 3: pointer.CursorCrosshair, 4: pointer.CursorText, 5: pointer.CursorEastWestResize, 6: pointer.CursorNorthSouthResize,
	7: pointer.CursorNorthWestSouthEastResize, 8: pointer.CursorNorthEastSouthWestResize, 9: pointer.CursorColResize, 10: pointer.CursorRowResize,
	11: pointer.CursorPointer, 13: pointer.CursorGrab, 14: pointer.CursorGrabbing, 17: pointer.CursorAllScroll, 18: pointer.CursorWait,
	19: pointer.CursorProgress, 20: pointer.CursorNotAllowed,
}

func (p *page) cursor(v *view) pointer.Cursor { return cursors[v.pointer()] }
