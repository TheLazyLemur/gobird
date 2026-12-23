package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// savedSpace is what a restart keeps of a Space. The engine keeps the logins itself.
type savedSpace struct {
	Name, Profile        string
	Agent, Task, ByAgent bool
	Shown                bool
	Active               int
	Tabs                 []string
}

func (a *app) sessionPath() string { return filepath.Join(a.root, "session.json") }

func (a *app) save() error {
	shown := a.shownSpace()
	var saved []savedSpace
	for _, s := range a.list() {
		s.mu.Lock()
		one := savedSpace{Name: s.name, Profile: s.profile, Agent: s.controller == agent, Task: s.task, ByAgent: s.byAgent, Shown: s == shown, Active: s.active}
		for _, v := range s.tabs {
			one.Tabs = append(one.Tabs, v.url())
		}
		s.mu.Unlock()
		saved = append(saved, one)
	}
	if len(saved) == 0 {
		return nil
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(a.sessionPath()); err == nil && string(old) == string(data) {
		return nil
	}
	if err := os.WriteFile(a.sessionPath()+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(a.sessionPath()+".new", a.sessionPath())
}

func (a *app) keepSaved() {
	for range time.Tick(2 * time.Second) {
		a.save()
	}
}

// restore opens what the last run had, and tells whether there was anything.
func (a *app) restore() (bool, error) {
	data, err := os.ReadFile(a.sessionPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	var saved []savedSpace
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		return false, err
	}
	for _, one := range saved {
		if len(one.Tabs) == 0 {
			continue
		}
		c := human
		if one.Agent {
			c = agent
		}
		s, failed := a.newSpace(one.Name, one.Profile, c, one.Tabs[0])
		if failed != nil {
			err = errors.Join(err, failed)
			continue
		}
		for _, url := range one.Tabs[1:] {
			err = errors.Join(err, s.open(url))
		}
		s.mu.Lock()
		s.task, s.byAgent, s.active = one.Task, one.ByAgent, min(max(0, one.Active), len(s.tabs)-1)
		s.mu.Unlock()
		if one.Shown {
			a.show(s)
		}
	}
	a.refresh()
	return len(a.list()) > 0, err
}
