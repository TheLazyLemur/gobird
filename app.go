package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
)

// app is the browser: its Spaces, and an engine for each profile that they use.
type app struct {
	root      string // has a directory for each profile
	screen    screenSize
	changed   chan struct{}
	clipboard clipboard

	starting sync.Mutex // held while an engine starts, so that a profile gets only one
	hubs     map[string]*hub

	mu            sync.Mutex
	spaces        []*space
	shown         *space
	focused       bool // the window has the keyboard
	width, height int  // of the pages
	scale         float64
}

func newApp(root string, screen screenSize, clip clipboard) *app {
	return &app{root: root, screen: screen, clipboard: clip, scale: 1, focused: true,
		changed: make(chan struct{}, 1), hubs: map[string]*hub{}}
}

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (a *app) newSpace(name, profile string, c controller, url string) (*space, error) {
	if !plainName.MatchString(name) || !plainName.MatchString(profile) {
		return nil, errors.New("names of Spaces and profiles take letters, digits, - and _")
	}
	if a.find(name) != nil {
		return nil, fmt.Errorf("there is a Space %s already", name)
	}
	h, err := a.engine(profile)
	if err != nil {
		return nil, err
	}
	s := &space{name: name, profile: profile, app: a, hub: h, controller: c}
	if err := s.open(url); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.spaces = append(a.spaces, s)
	if a.shown == nil {
		a.shown = s
	}
	a.mu.Unlock()
	a.refresh()
	return s, nil
}

func (a *app) profiles() []string {
	entries, _ := os.ReadDir(a.root) // sorted
	var names []string
	for _, e := range entries {
		if e.IsDir() && plainName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func (a *app) engine(profile string) (*hub, error) {
	a.starting.Lock()
	defer a.starting.Unlock()
	if h := a.hubs[profile]; h != nil {
		select {
		case <-h.done: // it crashed, so start another
		default:
			return h, nil
		}
	}
	directory := filepath.Join(a.root, profile)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return nil, err
	}
	h, err := startHub(directory, a.changed, a.clipboard)
	if err == nil {
		a.hubs[profile] = h
	}
	return h, err
}

func (a *app) newView(h *hub) (*view, error) {
	a.mu.Lock()
	w, height, scale := a.width, a.height, a.scale
	a.mu.Unlock()
	return h.newView(w, height, scale, a.screen)
}

func (a *app) list() []*space     { a.mu.Lock(); defer a.mu.Unlock(); return slices.Clone(a.spaces) }
func (a *app) shownSpace() *space { a.mu.Lock(); defer a.mu.Unlock(); return a.shown }

func (a *app) find(name string) *space {
	for _, s := range a.list() {
		if s.name == name {
			return s
		}
	}
	return nil
}

func (a *app) show(s *space) {
	a.mu.Lock()
	a.shown = s
	a.mu.Unlock()
	a.refresh()
}

func (a *app) focus(focused bool) {
	a.mu.Lock()
	a.focused = focused
	a.mu.Unlock()
	a.refresh()
}

func (a *app) resize(w, h int, scale float64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.width, a.height, a.scale = w, h, scale
	for _, s := range a.spaces {
		for _, v := range s.list() {
			v.resize(w, h, scale)
		}
	}
}

func (a *app) closeSpace(c controller, s *space) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	a.mu.Lock()
	index := slices.Index(a.spaces, s)
	if len(a.spaces) < 2 || index < 0 {
		a.mu.Unlock()
		return errors.New("the last Space stays")
	}
	a.spaces = slices.Delete(a.spaces, index, index+1)
	if a.shown == s {
		a.shown = a.spaces[max(0, index-1)]
	}
	a.mu.Unlock()
	for _, v := range s.list() {
		v.destroy()
	}
	a.refresh()
	return nil
}

// refresh tells each page whether it is in use. The agent's pages are, whether or not their Space is shown.
func (a *app) refresh() {
	a.mu.Lock()
	for _, s := range a.spaces {
		current, byAgent := s.tab(), s.who() == agent
		for _, v := range s.list() {
			active := v == current && (byAgent || s == a.shown)
			v.setActive(active, active && (byAgent || a.focused))
		}
		if s == a.shown {
			e := begin("active_view_changed")
			e.bool(true)
			e.u64(current.id)
			s.hub.conn.send(e.data, nil)
		}
	}
	a.mu.Unlock()
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

// close ends the engines side by side, as each takes a moment to save its profile.
func (a *app) close() error {
	a.starting.Lock()
	defer a.starting.Unlock()
	errs := make(chan error)
	for _, h := range a.hubs {
		go func() { errs <- h.close() }()
	}
	var err error
	for range a.hubs {
		err = errors.Join(err, <-errs)
	}
	return err
}
