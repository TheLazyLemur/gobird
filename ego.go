package main

import (
	"bufio"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ego/sdk.js is the SDK of ego lite, as built from github.com/citrolabs/ego-lite, and GUIDE.md is its manual.
// host.mjs is ours, and gives the SDK what ego's own browser does, by way of egoSession.
//
//go:embed ego
var egoFiles embed.FS

// runScript becomes Node, which runs a script that uses ego's SDK.
func runScript(args []string) error {
	node, err := exec.LookPath("node")
	if err != nil {
		return errors.New("scripts need Node.js 22 or later")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	directory := filepath.Join(cache, "gobird")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"package.json", "sdk.js", "host.mjs"} {
		data, _ := egoFiles.ReadFile("ego/" + name)
		path := filepath.Join(directory, name)
		if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
			continue
		}
		temporary := fmt.Sprintf("%s.%d", path, os.Getpid()) // as others may be running it
		if err := errors.Join(os.WriteFile(temporary, data, 0o600), os.Rename(temporary, path)); err != nil {
			return err
		}
	}
	sdk := filepath.Join(directory, "sdk.js")
	if len(args) > 1 && args[0] == "--sdk-path" {
		sdk, args = args[1], args[2:]
	}
	return syscall.Exec(node, append([]string{"node", filepath.Join(directory, "host.mjs"), socketPath(), sdk}, args...), os.Environ())
}

// guide is ego's own, with the name changed and the differences added.
func guide() string {
	text, _ := egoFiles.ReadFile("ego/GUIDE.md")
	differences, _ := egoFiles.ReadFile("ego/DIFFERENCES.md")
	lines := slices.DeleteFunc(strings.SplitAfter(string(text), "\n"), func(line string) bool {
		return strings.Contains(line, "references/clearing-state.md") // gobird can't clear anything
	})
	end := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "[ego-browser:skill] end of guide") })
	lines = slices.Insert(lines, max(end, 0), string(differences))
	return strings.NewReplacer(
		"read `references/install.md` in the ego-browser Skill directory and follow the instructions for your operating system", "see \"Start\" in the gobird Skill",
		"ego-browser", "gobird").Replace(strings.Join(lines, ""))
}

// egoSession is one script. It asks in lines of JSON, and gets answers and events in the same way.
type egoSession struct {
	app  *app
	conn net.Conn

	mu       sync.Mutex
	hubs     map[*hub]bool
	attached map[*view]bool // it wants the events of these pages
	choosers map[*view]bool // it answers the file pickers of these
	films    map[*view]chan struct{}
	folder   string // for downloads
	pastes   *hub   // that has what this script pastes
	files    map[string]*egoDownload
	writing  sync.Mutex
}

type egoRequest struct {
	ID      int
	Op      string
	Args    []json.RawMessage
	Space   int
	Message *cdpRequest
}

type egoError struct{ message, code string }

func (e *egoError) Error() string { return e.message }

func serveEgo(a *app, c net.Conn, in *bufio.Reader) {
	e := &egoSession{app: a, conn: c, hubs: map[*hub]bool{}, attached: map[*view]bool{}, choosers: map[*view]bool{},
		films: map[*view]chan struct{}{}, files: map[string]*egoDownload{}}
	defer e.close()
	lines := json.NewDecoder(in)
	for {
		var r egoRequest
		if lines.Decode(&r) != nil {
			return
		}
		if r.Op == "cdp" {
			e.cdp(r)
			continue
		}
		go func() {
			result, err := e.do(r)
			answer := map[string]any{"id": r.ID, "result": result}
			if err != nil {
				failure := &egoError{err.Error(), "EGO_OPERATION_FAILED"}
				errors.As(err, &failure)
				answer = map[string]any{"id": r.ID, "error": failure.message, "code": failure.code}
			}
			e.send(answer)
		}()
	}
}

func (e *egoSession) close() {
	e.mu.Lock()
	pastes := e.pastes
	hubs, attached := slices.Collect(maps.Keys(e.hubs)), slices.Collect(maps.Keys(e.attached))
	e.mu.Unlock()
	for _, h := range hubs {
		h.listen(e, nil)
		h.watchDownloads(e, nil)
	}
	if pastes != nil {
		pastes.setPasting(nil)
	}
	for _, v := range attached {
		e.stopScreencast(v)
		v.hub.tools.watchConsole(v.id, networkKey{e, v}, nil)
		v.hub.tools.watchNetwork(v.id, networkKey{e, v}, nil)
	}
}

func (e *egoSession) send(m any) {
	data, err := json.Marshal(m)
	if err != nil {
		data, _ = json.Marshal(map[string]any{"failed": err.Error()})
	}
	e.writing.Lock()
	defer e.writing.Unlock()
	e.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)) // so that a stuck script does not hold up the browser
	if _, err := e.conn.Write(append(data, '\n')); err != nil {
		e.conn.Close()
	}
}

func (e *egoSession) space(id int) (*space, error) {
	if id == 0 {
		return nil, &egoError{"Task space not selected", "EGO_TASK_SPACE_NOT_SELECTED"}
	}
	for _, s := range e.app.list() {
		if s.id == id {
			e.mu.Lock()
			known := e.hubs[s.hub]
			e.hubs[s.hub] = true
			e.mu.Unlock()
			if !known {
				s.hub.listen(e, e.event)
			}
			return s, nil
		}
	}
	return nil, &egoError{fmt.Sprintf("Task space not found: %d", id), "EGO_TASK_SPACE_NOT_FOUND"}
}

// working is the Space, if the agent has control of it.
func (e *egoSession) working(id int) (*space, error) {
	s, err := e.space(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.controller == agent {
		return s, nil
	}
	if !s.task {
		return nil, &egoError{"The task space has not been claimed by the agent", "EGO_TASK_SPACE_INACTIVE"}
	}
	reason := s.reason
	if reason == "" {
		reason = "manual_takeover"
	}
	return nil, &egoError{reason, "EGO_TASK_SPACE_USER_IN_CONTROL"}
}

func (s *space) describe() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := map[string]any{"id": s.id, "taskId": s.name, "name": s.name, "createdBy": "user", "ownership": "user", "profileId": s.profile, "profileName": s.profile}
	if s.byAgent {
		d["createdBy"] = "agent"
	}
	switch {
	case s.controller == agent:
		d["ownership"] = "agent"
	case s.task:
		d["ownership"] = "agentDelegatedToUser"
	}
	titles := []string{}
	for _, v := range s.tabs {
		titles = append(titles, v.title())
	}
	d["recentTabTitles"] = titles
	return d
}

func (e *egoSession) do(r egoRequest) (any, error) {
	word := func(i int) string {
		var s string
		if i < len(r.Args) {
			json.Unmarshal(r.Args[i], &s)
		}
		return s
	}
	number := func(i int) float64 {
		var n float64
		if i < len(r.Args) {
			json.Unmarshal(r.Args[i], &n)
		}
		return n
	}
	switch r.Op {
	case "instance":
		return instance, nil
	case "getBrowserVersion":
		return map[string]any{"currentVersion": "0.0.0.0", "updateAvailable": false}, nil
	case "listProfiles":
		profiles := []map[string]any{}
		names := e.app.profiles()
		if !slices.Contains(names, "default") {
			names = append(names, "default")
		}
		for _, name := range names {
			profiles = append(profiles, map[string]any{"id": name, "name": name, "isDefault": name == "default"})
		}
		return map[string]any{"profiles": profiles}, nil
	case "listTaskSpaces":
		spaces := []any{}
		for _, s := range e.app.list() {
			spaces = append(spaces, s.describe())
		}
		return map[string]any{"taskSpaces": spaces}, nil
	case "createTaskSpace":
		profile := word(1)
		if profile == "" {
			profile = "default"
		} else if profile != "default" && !slices.Contains(e.app.profiles(), profile) {
			return nil, &egoError{"Profile not found", "EGO_PROFILE_NOT_FOUND"}
		}
		s, err := e.app.newSpace(word(0), profile, agent, "about:blank")
		if err != nil {
			return nil, err
		}
		return map[string]any{"taskId": s.name, "id": s.id, "name": s.name}, nil
	case "claimTaskSpace", "takeOverTaskSpace":
		id := r.Space
		if r.Op == "claimTaskSpace" {
			id = int(number(0))
		}
		s, err := e.space(id)
		if err != nil {
			return nil, err
		}
		if name := word(1); name != "" && name != s.name {
			s.mu.Lock()
			s.name = name
			s.mu.Unlock()
		}
		s.give(agent, "")
		if r.Op == "takeOverTaskSpace" {
			return fmt.Sprintf("%d has been taken over by the agent.", s.id), nil
		}
		return map[string]any{"taskId": s.name, "id": s.id, "name": s.name}, nil
	}
	s, err := e.working(r.Space)
	if err != nil {
		return nil, err
	}
	switch r.Op {
	case "closeTaskSpace":
		return fmt.Sprintf("%d task space closed.", s.id), e.app.closeSpace(agent, s)
	case "completeTaskSpace":
		s.finish()
		return fmt.Sprintf("%d task space completed.", s.id), nil
	case "handOffTaskSpace":
		s.give(human, "")
		return fmt.Sprintf("%d has been handed off to the user.", s.id), nil
	case "setClipboard":
		p := &pasting{read: make(chan struct{})}
		if err := json.Unmarshal(r.Args[0], p); err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.pastes = s.hub
		e.mu.Unlock()
		s.hub.setPasting(p)
		return true, nil
	case "restoreClipboard":
		s.hub.mu.Lock()
		p := s.hub.pasting
		s.hub.mu.Unlock()
		if p != nil {
			select {
			case <-p.read:
				s.tab().settle()
			case <-time.After(500 * time.Millisecond): // the page did not want it
			}
			s.hub.setPasting(nil)
		}
		return true, nil
	case "setAgentTaskState":
		s.mu.Lock()
		s.doing = word(0)
		s.mu.Unlock()
		e.app.refresh()
		return fmt.Sprintf("%d state updated.", s.id), nil
	case "animationHighlightMouseToPosition":
		return fmt.Sprintf("%d mouse highlight shown.", s.id), nil
	case "createTab":
		v, err := s.openTab(word(0))
		if err != nil {
			return nil, err
		}
		return map[string]any{"targetId": v.target(), "url": v.url(), "title": v.title(), "active": true}, nil
	case "listTabs":
		tabs, current := []any{}, s.tab()
		for i, v := range s.list() {
			tabs = append(tabs, map[string]any{"index": i, "targetId": v.target(), "url": v.url(), "title": v.title(), "active": v == current})
		}
		return map[string]any{"tabs": tabs}, nil
	case "snapshot":
		var options object
		if err := json.Unmarshal(r.Args[0], &options); err != nil {
			return nil, err
		}
		v := s.tab()
		frames := v.frames(3 * time.Second)
		if root, _ := options["root"].(float64); options["scope"] == "subtree" {
			for _, f := range frames {
				if base := float64(f.document) * 1_000_000; root > base && root < base+1_000_000 {
					v = f
				}
			}
		}
		content, refs, err := v.snapshotAll(options, frames)
		if err != nil {
			return nil, &egoError{err.Error(), "EGO_SNAPSHOT_FAILED"}
		}
		if refs == nil {
			refs = []object{}
		}
		return object{"content": unlist(content, refs), "refs": refs}, nil
	}
	return nil, &egoError{"unknown operation " + r.Op, "EGO_INVALID_ARGUMENT"}
}
