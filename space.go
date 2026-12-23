package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

type controller int

const (
	human controller = iota
	agent
)

func (c controller) String() string { return [...]string{"human", "agent"}[c] }

// space is a group of tabs with one profile, controlled by the human or the agent. Input from the other is refused.
type space struct {
	id            int
	name, profile string
	app           *app
	hub           *hub

	mu         sync.Mutex
	controller controller
	tabs       []*view
	active     int
	origin     [2]int // of the page on the screen
	pointer    [2]int
	task       bool            // the agent works here, even while the human has control
	byAgent    bool            // the agent made it
	doing      string          // what the agent says it does
	held       map[string]bool // keys that the agent holds down
	heldIn     *view
	reason     string // why the human got control, if not by choice
}

func (s *space) who() controller { s.mu.Lock(); defer s.mu.Unlock(); return s.controller }
func (s *space) tab() *view      { s.mu.Lock(); defer s.mu.Unlock(); return s.tabs[s.active] }
func (s *space) list() []*view   { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.tabs) }

func (s *space) toggle() {
	s.mu.Lock()
	next := 1 - s.controller
	s.mu.Unlock()
	s.give(next, "")
}

// give hands over control. A Space that the agent once had stays its task until it says it is finished.
func (s *space) give(c controller, reason string) {
	s.mu.Lock()
	s.controller, s.reason = c, reason
	s.task = s.task || c == agent
	s.mu.Unlock()
	s.app.refresh()
}

func (s *space) finish() {
	s.mu.Lock()
	s.controller, s.task, s.doing, s.reason = human, false, "", ""
	s.mu.Unlock()
	s.app.refresh()
}

// as runs an action if that party has control. The agent's longer actions are many of these, so a takeover stops them.
func (s *space) as(c controller, action func(*view) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.controller != c {
		return fmt.Errorf("the %s has control of %s", s.controller, s.name)
	}
	return action(s.tabs[s.active])
}

func (s *space) allowed(c controller) error { return s.as(c, func(*view) error { return nil }) }

// add makes a view the active tab. It also gets the pages that its own page opens.
func (s *space) add(v *view) {
	v.opened = s.add
	v.closed = func() { go s.remove(v) } // it can wait for the Hub, whose messages this is called for
	s.mu.Lock()
	s.tabs = append(s.tabs, v)
	s.active = len(s.tabs) - 1
	s.mu.Unlock()
	s.app.refresh()
	s.hub.tell(v, "opened", nil)
}

func (s *space) open(url string) error { _, err := s.openTab(url); return err }

func (s *space) openTab(url string) (*view, error) {
	v, err := s.app.newView(s.hub)
	if err != nil {
		return nil, err
	}
	s.add(v)
	// Code cannot run in a tab without a page. DevTools have to come before the first real page too, as the engine
	// stops for seconds if they come while that loads.
	v.mu.Lock()
	left := v.left
	v.mu.Unlock()
	if err := v.load("about:blank"); err != nil {
		return nil, err
	}
	select {
	case <-left:
	case <-time.After(3 * time.Second):
	}
	if err := v.ask(nil, "void 0"); err != nil {
		return v, err
	}
	if url == "" || url == "about:blank" {
		return v, nil
	}
	return v, v.load(address(url))
}

// activate has the agent work in a tab.
func (s *space) activate(v *view) error {
	err := s.as(agent, func(*view) error {
		index := slices.Index(s.tabs, v)
		if index < 0 {
			return errors.New("the tab is closed")
		}
		if s.active == index {
			return errNothing
		}
		s.active = index
		return nil
	})
	if err == errNothing {
		return nil
	}
	s.app.refresh()
	return err
}

var errNothing = errors.New("")

func (s *space) newTab(c controller, url string) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	return s.open(url)
}

func (s *space) selectTab(c controller, index int) error {
	err := s.as(c, func(*view) error {
		if index < 0 || index >= len(s.tabs) {
			return fmt.Errorf("no tab %d", index)
		}
		s.active = index
		return nil
	})
	s.app.refresh()
	return err
}

func (s *space) closeTab(c controller, index int) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	tabs := s.list()
	if index < 0 || index >= len(tabs) {
		return fmt.Errorf("no tab %d", index)
	}
	return s.remove(tabs[index])
}

func (s *space) remove(v *view) error {
	if tabs := s.list(); len(tabs) == 1 && tabs[0] == v {
		if err := s.open("about:blank"); err != nil {
			return err
		}
	}
	s.mu.Lock()
	index := slices.Index(s.tabs, v)
	if index >= 0 {
		s.tabs = slices.Delete(s.tabs, index, index+1)
		if s.active > index || s.active == len(s.tabs) {
			s.active--
		}
	}
	s.mu.Unlock()
	if index >= 0 {
		v.destroy()
		s.hub.tell(v, "closed", nil)
	}
	s.app.refresh()
	return nil
}

func address(url string) string {
	if strings.Contains(url, "://") || strings.HasPrefix(url, "about:") {
		return url
	}
	return "https://" + url
}

func (s *space) load(c controller, url string) error {
	return s.as(c, func(v *view) error { return v.load(address(url)) })
}

func (s *space) mouse(c controller, m mouseEvent) error {
	return s.as(c, func(v *view) error {
		s.pointer = [2]int{m.x, m.y}
		m.screenX, m.screenY = s.origin[0]+m.x, s.origin[1]+m.y
		return v.mouse(m)
	})
}

func (s *space) key(c controller, k keyEvent) error {
	return s.as(c, func(v *view) error { return v.key(k) })
}

func (s *space) moveTo(c controller, x, y int) error {
	s.mu.Lock()
	from := s.pointer
	s.mu.Unlock()
	dx, dy := float64(x-from[0]), float64(y-from[1])
	steps := max(2, int(math.Hypot(dx, dy)/40))
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		m := mouseEvent{kind: mouseMove, x: from[0] + int(math.Round(dx*t)), y: from[1] + int(math.Round(dy*t))}
		if err := s.mouse(c, m); err != nil {
			return err
		}
		time.Sleep(8 * time.Millisecond)
	}
	return nil
}

func (s *space) click(c controller, x, y int) error {
	if err := s.moveTo(c, x, y); err != nil {
		return err
	}
	if err := s.mouse(c, mouseEvent{kind: mouseDown, x: x, y: y, button: 1, buttons: 1, clicks: 1}); err != nil {
		return err
	}
	time.Sleep(40 * time.Millisecond)
	return s.mouse(c, mouseEvent{kind: mouseUp, x: x, y: y, button: 1, clicks: 1})
}

func (s *space) scroll(c controller, notches float64) error {
	s.mu.Lock()
	at := s.pointer
	s.mu.Unlock()
	return s.mouse(c, mouseEvent{kind: mouseWheel, x: at[0], y: at[1], notches: notches})
}

func (s *space) press(c controller, k keyEvent) error {
	if err := s.key(c, k); err != nil {
		return err
	}
	time.Sleep(15 * time.Millisecond)
	k.up, k.char = true, 0
	return s.key(c, k)
}

func (s *space) typeText(c controller, text string) error {
	for _, char := range text {
		if err := s.press(c, keyFor(char)); err != nil {
			return err
		}
	}
	return nil
}

func (s *space) pressNamed(c controller, name string) error {
	k, ok := namedKeys[name]
	if !ok {
		return fmt.Errorf("unknown key %q", name)
	}
	return s.press(c, k)
}

// clickOn finds an element by its number, brings it into view and clicks it with the mouse.
func (s *space) clickOn(c controller, ref int) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	x, y, err := s.tab().reveal(ref)
	if err != nil {
		return err
	}
	return s.click(c, x, y)
}

func (s *space) hover(c controller, ref int) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	x, y, err := s.tab().reveal(ref)
	if err != nil {
		return err
	}
	return s.moveTo(c, x, y)
}

// focusOn clicks a field until it has the focus, as some pages put another in its place when it is first used.
func (s *space) focusOn(c controller, ref int) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	n, err := s.tab().find(ref)
	if err != nil {
		return err
	}
	if !n.editable && !n.password {
		return fmt.Errorf("element %d takes no text", ref)
	}
	x, y, err := s.tab().reveal(ref)
	if err != nil {
		return err
	}
	for range 6 {
		if err := s.click(c, x, y); err != nil {
			return err
		}
		for range 5 {
			time.Sleep(100 * time.Millisecond)
			t, err := s.tab().readTree()
			if err != nil {
				return err
			}
			if slices.ContainsFunc(t.nodes, func(n *node) bool { return n.focused && (n.editable || n.password) }) {
				return nil
			}
		}
		// It may have moved while the page was loading, or be gone, with another in its place.
		if nx, ny, err := s.tab().reveal(ref); err == nil {
			x, y = nx, ny
		}
	}
	return fmt.Errorf("element %d did not take the focus, so read the page again", ref)
}

// fill replaces what is in a field.
func (s *space) fill(c controller, ref int, text string) error {
	if err := s.focusOn(c, ref); err != nil {
		return err
	}
	if err := s.as(c, (*view).selectAll); err != nil {
		return err
	}
	if text == "" {
		return s.pressNamed(c, "Backspace")
	}
	return s.typeText(c, text)
}

// wait looks for words in the page, its title or its address until they are there.
func (s *space) wait(words string, limit time.Duration) error {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if page, err := s.tab().read(true); err == nil && strings.Contains(page, words) {
			return nil
		}
	}
	return fmt.Errorf("%q did not appear in %s", words, limit)
}
