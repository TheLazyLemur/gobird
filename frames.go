package main

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The engine keeps iframes of other sites in processes of their own, where DevTools does not reach. An extension does, so
// gobird brings one along. The engine loads it from a folder for as long as it runs, and nothing gets installed.
//
//go:embed extension
var extensionFiles embed.FS

// bridge is the way to the extension of one engine, which asks for commands and brings the results.
type bridge struct {
	server   *http.Server
	folder   string
	commands chan bridgeCommand
	ready    chan struct{} // closed once the extension runs
	started  sync.Once

	mu      sync.Mutex
	last    int
	waiting map[int]chan bridgeResult
}

type bridgeCommand struct {
	ID    int    `json:"id"`
	Op    string `json:"op"`
	Tab   uint64 `json:"tab"`
	Frame int    `json:"frame"`
	Code  string `json:"code,omitempty"`
}

type bridgeResult struct {
	ID     int
	Result json.RawMessage
	Error  string
}

func newBridge(profile string) (*bridge, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := "/" + rand.Text()
	b := &bridge{folder: filepath.Join(profile, "gobird-extension"), commands: make(chan bridgeCommand, 100), ready: make(chan struct{}),
		waiting: map[int]chan bridgeResult{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+secret, b.serve)
	b.server = &http.Server{Handler: mux}
	go b.server.Serve(l)

	address, _ := json.Marshal("http://" + l.Addr().String() + secret)
	err = os.MkdirAll(b.folder, 0o700)
	for _, name := range []string{"manifest.json", "background.js"} {
		data, _ := extensionFiles.ReadFile("extension/" + name)
		err = errors.Join(err, os.WriteFile(filepath.Join(b.folder, name), data, 0o600))
	}
	err = errors.Join(err, os.WriteFile(filepath.Join(b.folder, "address.js"), fmt.Appendf(nil, "const address = %s\n", address), 0o600))
	if err != nil {
		b.server.Close()
		return nil, err
	}
	return b, nil
}

func (b *bridge) serve(w http.ResponseWriter, r *http.Request) {
	var result bridgeResult
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 100<<20)).Decode(&result) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if result.ID != 0 {
		b.mu.Lock()
		if answer := b.waiting[result.ID]; answer != nil {
			answer <- result
			delete(b.waiting, result.ID)
		}
		b.mu.Unlock()
		return
	}
	b.started.Do(func() { close(b.ready) })
	list := []bridgeCommand{}
	select {
	case c := <-b.commands:
		list = append(list, c)
		for len(b.commands) > 0 {
			list = append(list, <-b.commands)
		}
	case <-r.Context().Done():
	case <-time.After(20 * time.Second):
	}
	json.NewEncoder(w).Encode(list)
}

func (b *bridge) call(c bridgeCommand, limit time.Duration) (json.RawMessage, error) {
	select {
	case <-b.ready:
	case <-time.After(3 * time.Second):
		return nil, errors.New("gobird's extension does not run")
	}
	answer := make(chan bridgeResult, 1)
	b.mu.Lock()
	b.last++
	c.ID = b.last
	b.waiting[c.ID] = answer
	b.mu.Unlock()
	defer func() { b.mu.Lock(); delete(b.waiting, c.ID); b.mu.Unlock() }()
	select {
	case b.commands <- c:
	case <-time.After(limit):
		return nil, errors.New("gobird's extension does not answer")
	}
	select {
	case r := <-answer:
		if r.Error != "" {
			return nil, errors.New(r.Error)
		}
		return r.Result, nil
	case <-time.After(limit):
		return nil, errors.New("the iframe does not answer")
	}
}

// inner is where a view is an iframe of another site, and not a tab. Code runs in it apart from the page's own, so that it
// has the page's elements but not its variables.
type inner struct {
	page   *view // the tab
	parent *view // the tab, or the iframe of another site that this one is in
	number int   // for the extension
	path   []int // the place among the frames of each window, from that of parent down
}

// The numbers in different frames must differ, as those in different documents.
var lastInner atomic.Int64

// placeCode finds where an iframe is, without a trace for the page.
const placeCode = `(()=>{const path=[];let own=true;for(let w=window;w!==w.parent;w=w.parent){let i=0;while(i<w.parent.length&&w.parent[i]!==w)i++;path.unshift(i)}
try{own=!!parent.document}catch{own=false}return JSON.stringify({path,own})})()`

// frames lists the iframes of other sites in a tab, those around others first. It leaves out those that do not answer in
// time, as they are still loading or hang.
func (v *view) frames(patience time.Duration) []*view {
	if v.hub.bridge == nil {
		return nil
	}
	data, err := v.hub.bridge.call(bridgeCommand{Op: "frames", Tab: v.id}, patience)
	var all []struct {
		FrameID, ParentFrameID int
		URL                    string
	}
	if err != nil || json.Unmarshal(data, &all) != nil || len(all) < 2 {
		return v.keepFrames(nil, "")
	}
	v.mu.Lock()
	known, same := v.inners, v.innersOf == string(data)
	v.mu.Unlock()
	if same { // so they are where they were
		return known
	}
	type place struct {
		Path []int
		Own  bool // the page around it reaches it
	}
	places := make([]*place, len(all))
	var wait sync.WaitGroup
	for i, f := range all {
		if f.FrameID == 0 {
			continue
		}
		wait.Go(func() {
			data, err := v.hub.bridge.call(bridgeCommand{Op: "run", Tab: v.id, Frame: f.FrameID, Code: placeCode}, patience)
			var text string
			var p place
			if err == nil && json.Unmarshal(data, &text) == nil && json.Unmarshal([]byte(text), &p) == nil {
				places[i] = &p
			}
		})
	}
	wait.Wait()
	order, list := []int{}, string(data)
	for i, p := range places {
		if p == nil && all[i].FrameID != 0 {
			list = "" // to ask it again
		}
		if p != nil && !p.Own {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return len(places[a].Path) - len(places[b].Path) })
	found := []*view{}
	depth := map[*view][]int{}
	for _, i := range order {
		f, path := all[i], places[i].Path
		parent, skip := v, 0
		for _, other := range found {
			if at := depth[other]; len(at) < len(path) && slices.Equal(at, path[:len(at)]) && len(at) > skip {
				parent, skip = other, len(at)
			}
		}
		n := v.innerView(f.FrameID)
		n.mu.Lock()
		n.address = f.URL
		n.inner = &inner{v, parent, f.FrameID, path[skip:]}
		n.mu.Unlock()
		found, depth[n] = append(found, n), path
	}
	return v.keepFrames(found, list)
}

// innerView is the same for an iframe each time, as it holds what is known of its page.
func (v *view) innerView(number int) *view {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, f := range v.inners {
		if f.inner.number == number {
			return f
		}
	}
	return &view{hub: v.hub, id: v.id, left: v.left, document: int(1_000_000 + lastInner.Add(1)), inner: &inner{page: v, number: number}}
}

func (v *view) keepFrames(found []*view, list string) []*view {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.inners, v.innersOf = found, list
	return found
}

// page is the tab that an iframe is in, or the view itself.
func (v *view) page() *view {
	if v.inner != nil {
		return v.inner.page
	}
	return v
}

// corner is where in the tab an iframe begins, in the units of the page.
func (v *view) corner() (x, y float64, err error) {
	for f := v; f.inner != nil; f = f.inner.parent {
		var at [2]float64
		if err := f.inner.parent.ask(&at, "GB.cornerOf(GB.owner(%s))", f.inner.path); err != nil {
			return 0, 0, err
		}
		x, y = x+at[0], y+at[1]
	}
	return x, y, nil
}

// inject runs code in an iframe of another site, and returns the text that it results in.
func (v *view) inject(code string, limit time.Duration) (string, error) {
	data, err := v.hub.bridge.call(bridgeCommand{Op: "run", Tab: v.id, Frame: v.inner.number, Code: code}, limit)
	if err != nil {
		if strings.Contains(err.Error(), "Frame not found") || strings.Contains(err.Error(), "Invalid tab") {
			return "", refuse("No target with given id found")
		}
		return "", err
	}
	var text string
	if json.Unmarshal(data, &text) != nil {
		return "", errGone // its page changed meanwhile
	}
	return text, nil
}

// prepareInner puts page.js in an iframe. Each time it does, the numbers in it are new.
func (v *view) prepareInner() error {
	if v.prepared != 0 {
		return nil
	}
	v.document = int(1_000_000 + lastInner.Add(1))
	base := v.document * 1_000_000
	install := strings.Replace(strings.TrimSpace(pageSource), "})(BASE)", fmt.Sprintf("})(%d)", base), 1)
	if _, err := v.inject(fmt.Sprintf("window.%s=%s;'there'", pageName, install), 5*time.Second); err != nil {
		return err
	}
	v.prepared = 1
	return nil
}

// exchangeInner is what exchange is for the page of a tab, but here each answer comes to who asked.
func (v *view) exchangeInner(code string) (string, error) {
	text, err := v.inject(fmt.Sprintf("typeof %s==='undefined'?'gone ':%s.%s", pageName, pageName, code), 30*time.Second)
	if err != nil {
		return "", err
	}
	number, answer, _ := strings.Cut(text, " ")
	if number == "gone" {
		return "", errGone
	}
	return answer, nil
}

// snapshotAll is the text of a page with that of the iframes of other sites in it, at their place.
func (v *view) snapshotAll(options object, frames []*view) (content string, refs []object, err error) {
	var part struct {
		Content string
		Refs    []object
		Outside []struct {
			Path []int
			Pad  int
			Clip []float64
		}
	}
	if err := v.ask(&part, "GB.snapshot(%s)", options); err != nil {
		return "", nil, err
	}
	for _, ref := range part.Refs {
		if ref["frameId"] != nil {
			ref["frameId"] = v.frameOut(ref["frameId"])
		} else if v.inner != nil {
			ref["frameId"] = v.target()
		}
	}
	refs = part.Refs
	var out []string
	for _, line := range strings.Split(part.Content, "\n") {
		var n int
		if _, err := fmt.Sscanf(line, "\x01%d", &n); err != nil {
			out = append(out, line)
			continue
		}
		if n >= len(part.Outside) {
			continue
		}
		at := part.Outside[n]
		for _, f := range frames {
			if f.inner.parent != v || !slices.Equal(f.inner.path, at.Path) {
				continue
			}
			below := object{"scope": options["scope"], "interactiveOnly": options["interactiveOnly"], "clip": at.Clip}
			if below["scope"] == "subtree" {
				below["scope"] = "full_page"
			}
			text, more, err := f.snapshotAll(below, frames)
			if err != nil { // it went away, or does not answer
				continue
			}
			pad := strings.Repeat("  ", at.Pad)
			for _, line := range strings.Split(text, "\n") {
				out = append(out, pad+line)
			}
			refs = append(refs, more...)
		}
	}
	return strings.Join(out, "\n"), refs, nil
}

// unlist takes out the locators that several iframes have, as they no longer say which element is meant.
func unlist(content string, refs []object) string {
	times := map[string]int{}
	for _, ref := range refs {
		if loc, _ := ref["loc"].(string); loc != "" {
			times[loc]++
		}
	}
	for _, ref := range refs {
		if loc, _ := ref["loc"].(string); times[loc] > 1 {
			delete(ref, "loc")
			content = strings.ReplaceAll(content, fmt.Sprintf("ref=%.0f, loc=%s", ref["refId"], loc), fmt.Sprintf("ref=%.0f", ref["refId"]))
		}
	}
	return content
}
