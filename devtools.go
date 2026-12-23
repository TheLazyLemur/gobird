package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// devtools runs code in pages through the engine's DevTools server, which speaks Firefox's protocol. That server takes
// one client at a time and asks for no password, so we hold its only connection for as long as it is open.
type devtools struct {
	conn net.Conn
	lost func()

	mu       sync.Mutex
	err      error
	replies  map[string][]chan map[string]any // of an actor, which answers in order
	results  map[string]chan string           // of a console, which can lose answers or give them to later code
	consoles map[string]string                // of a watcher
	network  map[any]networkWatch
	tabs     map[string]uint64 // of an actor
	says     map[any]consoleWatch
	askedBy  map[string]uint64 // the last tab that asked for a URL
}

func dialDevtools(port int, lost func()) (*devtools, error) {
	var c net.Conn
	var err error
	for range 100 {
		if c, err = net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	d := &devtools{conn: c, lost: lost, replies: map[string][]chan map[string]any{}, consoles: map[string]string{},
		results: map[string]chan string{}}
	greeted := make(chan map[string]any, 1)
	d.replies["root"] = []chan map[string]any{greeted}
	go d.read()
	select {
	case m := <-greeted:
		if m != nil {
			return d, nil
		}
	case <-time.After(5 * time.Second):
	}
	c.Close()
	return nil, errors.New("another program holds the engine's DevTools")
}

func (d *devtools) read() {
	in := bufio.NewReader(promptReader{d.conn.(*net.TCPConn)})
	for {
		length, err := in.ReadString(':')
		n := 0
		if err == nil {
			n, err = strconv.Atoi(length[:len(length)-1])
		}
		data := make([]byte, n)
		if err == nil {
			_, err = io.ReadFull(in, data)
		}
		var m map[string]any
		if err == nil {
			err = json.Unmarshal(data, &m)
		}
		if err != nil {
			d.fail(err)
			return
		}
		if os.Getenv("GOBIRD_TRACE") == "2" {
			log.Printf("%s <- %.260s", time.Now().Format("05.000"), data)
		}
		d.dispatch(m)
	}
}

func (d *devtools) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err = err
	for _, waiting := range d.replies {
		for _, c := range waiting {
			close(c)
		}
	}
	d.replies = nil
	if d.lost != nil {
		d.lost()
	}
}

func (d *devtools) dispatch(m map[string]any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	from, _ := m["from"].(string)
	switch m["type"] {
	case nil:
		if waiting := d.replies[from]; len(waiting) > 0 {
			waiting[0] <- m
			d.replies[from] = waiting[1:]
		}
	case "evaluationResult":
		text, _ := m["result"].(string)
		if c := d.results[from]; c != nil {
			select {
			case c <- text:
			default:
			}
		}
	case "resources-available-array", "resources-updated-array":
		d.networkChanged(m)
		d.consoleSaid(from, m)
	case "target-available-form": // also after each navigation
		target, _ := m["target"].(map[string]any)
		d.consoles[from], _ = target["consoleActor"].(string)
		tab, _ := target["browsingContextID"].(float64)
		if d.tabs == nil {
			d.tabs = map[string]uint64{}
		}
		actor, _ := target["actor"].(string)
		d.tabs[from], d.tabs[actor] = uint64(tab), uint64(tab)
		for _, w := range d.network { // the ends of requests of the page before do not come
			for id := range w.open {
				if w.tab == uint64(tab) {
					delete(w.open, id)
					w.tell("Network.loadingFailed", networkRequest{id: id})
				}
			}
		}
	}
}

// post sends a request without waiting for the reply, which does not come if the page goes away.
func (d *devtools) post(to string, m map[string]any) error {
	m["to"] = to
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	if os.Getenv("GOBIRD_TRACE") == "2" {
		log.Printf("%s -> %.120s", time.Now().Format("05.000"), data)
	}
	_, err = fmt.Fprintf(d.conn, "%d:%s", len(data), data)
	return err
}

func (d *devtools) request(to string, m map[string]any) (map[string]any, error) {
	m["to"] = to
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	answer := make(chan map[string]any, 1)
	d.mu.Lock()
	if d.err != nil {
		defer d.mu.Unlock()
		return nil, d.err
	}
	d.replies[to] = append(d.replies[to], answer)
	if os.Getenv("GOBIRD_TRACE") == "2" {
		log.Printf("%s -> %.120s", time.Now().Format("05.000"), data)
	}
	_, err = fmt.Fprintf(d.conn, "%d:%s", len(data), data)
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case r := <-answer:
		if r == nil {
			return nil, errors.New("the engine closed its DevTools")
		}
		if r["error"] != nil {
			return nil, fmt.Errorf("DevTools: %v %v", r["error"], r["message"])
		}
		return r, nil
	case <-time.After(10 * time.Second):
		return nil, errors.New("DevTools did not answer")
	}
}

// watch finds the tab of a view, and follows the console of whatever page is in it.
func (d *devtools) watch(view uint64) (watcher string, err error) {
	r, err := d.request("root", map[string]any{"type": "getTab", "browserId": view})
	if err != nil {
		return "", err
	}
	tab, _ := r["tab"].(map[string]any)
	name, _ := tab["actor"].(string)
	if r, err = d.request(name, map[string]any{"type": "getWatcher"}); err != nil {
		return "", err
	}
	watcher, _ = r["actor"].(string)
	_, err = d.request(watcher, map[string]any{"type": "watchTargets", "targetType": "frame"})
	return watcher, err
}

func (d *devtools) console(watcher string) (string, chan string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	name := d.consoles[watcher]
	if d.results[name] == nil {
		d.results[name] = make(chan string, 16)
	}
	return name, d.results[name]
}

type consoleWatch struct {
	tab   uint64
	since time.Time
	tell  func(map[string]any)
}

// watchConsole tells what a page writes to its console from now on, as events in Chrome's protocol.
func (d *devtools) watchConsole(tab uint64, key any, tell func(map[string]any)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.says == nil {
		d.says = map[any]consoleWatch{}
	}
	if tell == nil {
		delete(d.says, key)
	} else {
		d.says[key] = consoleWatch{tab, time.Now(), tell}
	}
}

func (d *devtools) consoleSaid(from string, m map[string]any) {
	groups, _ := m["array"].([]any)
	for _, g := range groups {
		group, _ := g.([]any)
		if len(group) != 2 || group[0] != "console-message" {
			continue
		}
		items, _ := group[1].([]any)
		for _, i := range items {
			item, _ := i.(map[string]any)
			at, _ := item["timeStamp"].(float64)
			values, _ := item["arguments"].([]any)
			args := []any{}
			for _, value := range values {
				switch value := value.(type) {
				case nil:
					args = append(args, map[string]any{"type": "object", "subtype": "null", "value": nil})
				case string:
					args = append(args, map[string]any{"type": "string", "value": value})
				case bool:
					args = append(args, map[string]any{"type": "boolean", "value": value})
				case float64:
					args = append(args, map[string]any{"type": "number", "value": value, "description": fmt.Sprint(value)})
				case map[string]any:
					args = append(args, map[string]any{"type": value["type"], "description": value["class"]})
				}
			}
			kind := item["level"]
			if kind == "warn" {
				kind = "warning"
			}
			for _, w := range d.says {
				if w.tab == d.tabs[from] && int64(at) >= w.since.UnixMilli() {
					w.tell(map[string]any{"type": kind, "args": args, "timestamp": at, "executionContextId": 0})
				}
			}
		}
	}
}

type networkRequest struct {
	id          int64
	url, method string
}

type networkWatch struct {
	tab  uint64
	open map[int64]bool // requests that have not ended
	tell func(event string, r networkRequest)
}

// watchNetwork tells of the requests of a tab, by their events in Chrome's protocol. The engine sends them for each tab
// that is watched.
func (d *devtools) watchNetwork(tab uint64, key any, tell func(string, networkRequest)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.network == nil {
		d.network = map[any]networkWatch{}
	}
	if tell == nil {
		delete(d.network, key)
	} else {
		d.network[key] = networkWatch{tab, map[int64]bool{}, tell}
	}
}

func (d *devtools) whoAsked(url string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.askedBy[url]
}

func (d *devtools) networkChanged(m map[string]any) {
	groups, _ := m["array"].([]any)
	for _, g := range groups {
		group, _ := g.([]any)
		if len(group) != 2 || group[0] != "network-event" {
			continue
		}
		items, _ := group[1].([]any)
		for _, i := range items {
			item, _ := i.(map[string]any)
			updates, updated := item["resourceUpdates"].(map[string]any)
			event := "Network.requestWillBeSent"
			if updated {
				if updates["responseContentAvailable"] != true {
					continue
				}
				event = "Network.loadingFinished"
			}
			id, _ := item["resourceId"].(float64)
			tab, _ := item["browsingContextID"].(float64)
			r := networkRequest{id: int64(id)}
			r.url, _ = item["url"].(string)
			r.method, _ = item["method"].(string)
			if !updated {
				if d.askedBy == nil || len(d.askedBy) > 5000 {
					d.askedBy = map[string]uint64{}
				}
				d.askedBy[r.url] = uint64(tab)
			}
			for _, w := range d.network {
				if w.tab != uint64(tab) {
					continue
				}
				if !updated {
					w.open[r.id] = true
					time.AfterFunc(8*time.Second, func() { // the engine does not tell if a request was given up
						d.mu.Lock()
						defer d.mu.Unlock()
						if w.open[r.id] {
							delete(w.open, r.id)
							w.tell("Network.loadingFailed", r)
						}
					})
				} else if !w.open[r.id] {
					continue
				} else {
					delete(w.open, r.id)
				}
				w.tell(event, r)
			}
		}
	}
}

// promptReader acknowledges what comes at once. The server writes an answer in two parts, and the second waits until we
// have the first, which would otherwise take 40 ms each time.
type promptReader struct{ *net.TCPConn }

func (r promptReader) Read(p []byte) (int, error) {
	if raw, err := r.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) { unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_QUICKACK, 1) })
	}
	return r.TCPConn.Read(p)
}
