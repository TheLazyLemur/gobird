package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"math"
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/image/draw"
)

// This is as much of Chrome's DevTools protocol as ego's SDK uses, done with Ladybird's means. A page has the id of its
// tab for its target, its main frame and, with an S before it, its session.

type cdpRequest struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return e.Message }

func refuse(format string, values ...any) error {
	return &cdpError{-32000, fmt.Sprintf(format, values...)}
}

type object = map[string]any

// instance tells this run of gobird from others. The SDK keeps what it knows of pages by it.
var instance = fmt.Sprintf("%d-%d", os.Getpid(), time.Now().Unix())

func (v *view) target() string {
	if v.inner != nil {
		return fmt.Sprintf("%s-F%d", v.inner.page.target(), v.inner.number)
	}
	return fmt.Sprintf("T%s-%s-%d", instance, filepath.Base(v.hub.profile), v.id)
}

func (v *view) loader() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return fmt.Sprintf("L%d.%d", v.id, v.document)
}

func (v *view) targetInfo() object {
	info := object{"targetId": v.target(), "type": "page", "title": v.title(), "url": v.url(), "attached": true, "canAccessOpener": false,
		"browserContextId": filepath.Base(v.hub.profile)}
	if v.inner != nil {
		info["type"], info["title"], info["parentId"], info["parentFrameId"] = "iframe", "", v.inner.parent.target(), v.inner.parent.target()
	}
	if v.opener != nil {
		info["openerId"] = v.opener.target()
	}
	return info
}

func (v *view) mainFrame() object {
	url := v.url()
	return object{"id": v.target(), "loaderId": v.loader(), "url": url, "securityOrigin": url, "mimeType": "text/html"}
}

func (e *egoSession) cdp(r egoRequest) {
	m := r.Message
	if m == nil {
		return
	}
	s, err := e.working(r.Space)
	if err != nil {
		failure := &egoError{err.Error(), "EGO_CDP_SEND_FAILED"}
		errors.As(err, &failure)
		e.send(object{"failed": failure.message, "code": failure.code})
		return
	}
	act := func() {
		result, err := e.command(s, m)
		answer := object{"id": m.ID}
		if m.SessionID != "" {
			answer["sessionId"] = m.SessionID
		}
		if err != nil {
			failure := &cdpError{-32000, err.Error()}
			errors.As(err, &failure)
			answer["error"] = failure
		} else {
			if result == nil {
				result = object{}
			}
			answer["result"] = result
		}
		e.send(object{"cdp": answer})
	}
	go func() {
		start := time.Now()
		if os.Getenv("GOBIRD_TRACE") == "2" {
			log.Printf("cdp %s %.200s", m.Method, m.Params)
		}
		act()
		if d := time.Since(start); d > 700*time.Millisecond && os.Getenv("GOBIRD_TRACE") != "" {
			log.Printf("slow %v %s %.200s", d.Round(time.Millisecond), m.Method, m.Params)
		}
	}()
}

func (e *egoSession) page(s *space, target string) (*view, error) {
	for _, v := range s.list() {
		if v.target() == target {
			return v, nil
		}
		if strings.HasPrefix(target, v.target()+"-F") {
			v.mu.Lock()
			known := v.inners
			v.mu.Unlock()
			for _, f := range slices.Concat(known, v.frames(300*time.Millisecond)) {
				if f.target() == target {
					return f, nil
				}
			}
		}
	}
	return nil, refuse("No target with given id found")
}

func (e *egoSession) emit(v *view, method string, params object) {
	e.send(object{"cdp": object{"method": method, "params": params, "sessionId": "S" + v.target()}})
}

// event passes on what happens in tabs. It is called with a tab locked, so what it asks of that waits.
func (e *egoSession) event(v *view, name string, q *ask) {
	if v == nil {
		return
	}
	e.mu.Lock()
	attached, chooses := e.attached[v], e.choosers[v]
	e.mu.Unlock()
	if name == "opened" && v.opener != nil {
		v.opener.announcing.Add(1) // for the click that opened it to wait for
	}
	go func() {
		if name == "opened" && v.opener != nil {
			defer v.opener.announcing.Done()
		}
		switch {
		case name == "opened":
			for i := 0; v.opener != nil && i < 30 && v.url() == "about:blank"; i++ { // where a popup leads comes a moment later
				time.Sleep(5 * time.Millisecond)
			}
			e.send(object{"cdp": object{"method": "Target.targetCreated", "params": object{"targetInfo": v.targetInfo()}}})
		case name == "closed":
			e.send(object{"cdp": object{"method": "Target.targetDestroyed", "params": object{"targetId": v.target()}}})
		case !attached:
		case name == "left":
			e.emit(v, "Page.frameNavigated", object{"type": "Navigation", "frame": v.mainFrame()})
		case name == "answered" && q.blocks():
			e.emit(v, "Page.javascriptDialogClosed", object{"result": q.accepted, "userInput": q.value, "frameId": v.target()})
		case name == "asked" && q.blocks():
			e.dialogOpened(v, q)
		case name == "asked" && q.kind == "file" && chooses:
			var chosen object
			v.ask(&chosen, "GB.chooser()")
			mode := "selectSingle"
			if q.multiple {
				mode = "selectMultiple"
			}
			event := object{"frameId": v.target(), "mode": mode}
			if chosen["backendNodeId"] != nil {
				event["backendNodeId"] = chosen["backendNodeId"]
				event["frameId"] = v.frameOut(chosen["frameId"])
			}
			e.emit(v, "Page.fileChooserOpened", event)
		}
	}()
}

func (e *egoSession) dialogOpened(v *view, q *ask) {
	kind := q.kind
	if kind == "leave" {
		kind = "beforeunload"
	}
	e.emit(v, "Page.javascriptDialogOpening", object{"url": v.url(), "frameId": v.target(), "message": q.message, "type": kind,
		"hasBrowserHandler": true, "defaultPrompt": q.value})
}

// Frames within the page have ids that hold only there.
func (v *view) frameOut(id any) string {
	if s, _ := id.(string); s != "" && s != "top" {
		return v.target() + "/" + s
	}
	return v.target()
}

func (v *view) frameIn(id string) string {
	if _, inner, ok := strings.Cut(id, "/"); ok {
		return inner
	}
	return "top"
}

type cdpParams struct {
	TargetID, URL, FrameID                  string
	SessionID                               any // the number of a picture in screencasts
	Expression, FunctionDeclaration, Kind   string
	ObjectID, ObjectGroup, Text, Type, Key  string
	Button, Format, Behavior, DownloadPath  string
	PromptText, GUID, Code                  string
	ReturnByValue, AwaitPromise, Accept     bool
	Enabled, IgnoreCache, OwnProperties     bool
	CaptureBeyondViewport                   bool
	ContextID, ExecutionContextID           int
	BackendNodeID, NodeID                   int
	Modifiers, Buttons, ClickCount, Quality int
	MaxWidth, MaxHeight                     int
	X, Y, DeltaX, DeltaY                    float64
	Files                                   []string
	Arguments                               json.RawMessage
	Clip                                    *struct{ X, Y, Width, Height, Scale float64 }
}

func (p *cdpParams) node() object {
	return object{"backendNodeId": p.BackendNodeID, "nodeId": p.NodeID, "objectId": p.ObjectID}
}

func (e *egoSession) command(s *space, m *cdpRequest) (any, error) {
	var p cdpParams
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, &cdpError{-32602, "Invalid parameters: " + err.Error()}
		}
	}
	switch m.Method {
	case "Browser.getVersion":
		return object{"protocolVersion": "1.3", "product": "gobird", "userAgent": "Ladybird", "jsVersion": "", "revision": ""}, nil
	case "Browser.cancelDownload":
		return nil, e.cancelDownload(p.GUID)
	case "Target.setDiscoverTargets", "Target.setAutoAttach":
		return nil, nil
	case "Target.getTargets":
		infos := []object{}
		for _, v := range s.list() {
			infos = append(infos, v.targetInfo())
			for _, f := range v.frames(300 * time.Millisecond) {
				infos = append(infos, f.targetInfo())
			}
		}
		return object{"targetInfos": infos}, nil
	case "Target.createTarget":
		v, err := s.openTab(p.URL)
		if err != nil {
			return nil, err
		}
		return object{"targetId": v.target()}, nil
	case "Target.detachFromTarget":
		if v, err := e.page(s, strings.TrimPrefix(fmt.Sprint(p.SessionID), "S")); err == nil {
			e.mu.Lock()
			delete(e.attached, v)
			e.mu.Unlock()
		}
		return nil, nil
	case "Target.getTargetInfo", "Target.attachToTarget", "Target.activateTarget", "Target.closeTarget":
		if p.TargetID == "" {
			p.TargetID = strings.TrimPrefix(m.SessionID, "S")
		}
		v, err := e.page(s, p.TargetID)
		if err != nil {
			return nil, err
		}
		switch m.Method {
		case "Target.getTargetInfo":
			return object{"targetInfo": v.targetInfo()}, nil
		case "Target.attachToTarget":
			if v.inner != nil {
				return object{"sessionId": "S" + v.target()}, nil
			}
			e.mu.Lock()
			e.attached[v] = true
			e.mu.Unlock()
			for _, q := range v.pending() { // from before this script
				if q.blocks() {
					time.AfterFunc(20*time.Millisecond, func() { e.dialogOpened(v, q) })
				}
			}
			return object{"sessionId": "S" + v.target()}, nil
		case "Target.activateTarget":
			return nil, s.activate(v.page())
		}
		if v.inner != nil {
			return nil, refuse("an iframe can't be closed")
		}
		return object{"success": true}, s.remove(v)
	}
	v, err := e.page(s, strings.TrimPrefix(m.SessionID, "S"))
	if m.SessionID == "" {
		v, err = s.tab(), nil
	}
	if err != nil {
		return nil, &cdpError{-32001, "Session with given id not found."}
	}
	v.page().touch()
	if v.inner != nil && !forFrames(m.Method) {
		if m.Method == "Input.dispatchMouseEvent" { // which counts from the corner of the iframe
			x, y, err := v.corner()
			if err != nil {
				return nil, err
			}
			p.X, p.Y = p.X+x, p.Y+y
		}
		v = v.page()
	}
	return e.pageCommand(s, v, m.Method, &p)
}

// forFrames tells what an iframe of another site does itself, and not the tab that it is in.
func forFrames(method string) bool {
	switch method {
	case "Page.getFrameTree", "Page.createIsolatedWorld", "Page.getLayoutMetrics", "Input.insertText":
		return true
	case "Runtime.terminateExecution":
		return false
	}
	domain, action, _ := strings.Cut(method, ".")
	return domain == "Runtime" || domain == "DOM" || domain == "Accessibility" || domain != "Input" && (action == "enable" || action == "disable")
}

func (e *egoSession) pageCommand(s *space, v *view, method string, p *cdpParams) (any, error) {
	if p.Type == "mouseWheel" {
		v.wheeled.Store(true)
	} else if v := v.page(); v.wheeled.Swap(false) { // the engine scrolls smoothly, and the script measures where things are
		s.mu.Lock()
		at := s.pointer
		s.mu.Unlock()
		scale := v.cssScale()
		v.run(fmt.Sprintf("GB.still(%f,%f)", float64(at[0])/scale, float64(at[1])/scale), codeOptions{wait: true, byValue: true})
	}
	switch method {
	case "Page.enable", "Runtime.enable", "DOM.enable", "Accessibility.enable", "Runtime.runIfWaitingForDebugger",
		"Page.disable", "Runtime.disable", "DOM.disable":
		return nil, nil
	case "Network.disable":
		v.hub.tools.watchNetwork(v.id, networkKey{e, v}, nil)
		return nil, nil
	case "Network.enable":
		if v.inner != nil { // its requests come with those of the tab
			return nil, nil
		}
		return nil, e.watchNetwork(v)
	case "egoAutomated.ping": // ego asks its browser to hide the signs of an agent in this way, and ours has none
		return object{"result": "pong"}, nil
	case "egoAutomated.enable":
		v.hub.tools.watchConsole(v.id, networkKey{e, v}, nil)
		return nil, nil
	case "egoAutomated.disable":
		if err := v.watched(); err != nil {
			return nil, err
		}
		v.hub.tools.watchConsole(v.id, networkKey{e, v}, func(m object) { e.emit(v, "Runtime.consoleAPICalled", m) })
		_, err := v.hub.tools.request(v.watcher, object{"type": "watchResources", "resourceTypes": []string{"console-message"}})
		return nil, err
	case "Runtime.terminateExecution":
		return nil, v.hub.endPage(v)
	case "DOM.getDocument":
		var root object
		if err := v.ask(&root, "GB.describe(document)"); err != nil {
			return nil, err
		}
		return object{"root": root}, nil
	case "Page.bringToFront":
		return nil, s.activate(v)
	case "Page.navigate":
		return e.navigate(v, p.URL)
	case "Page.reload":
		return nil, v.reload()
	case "Page.stopLoading":
		return nil, v.send("view_stop_loading", func(*encoder) {})
	case "Page.getFrameTree":
		return e.frameTree(v)
	case "Page.createIsolatedWorld":
		var id int
		if err := v.ask(&id, "GB.contextOf(GB.frame(%s))", v.frameIn(p.FrameID)); err != nil {
			return nil, err
		}
		return object{"executionContextId": id}, nil
	case "Page.setInterceptFileChooserDialog":
		e.mu.Lock()
		if p.Enabled {
			e.choosers[v] = true
		} else {
			delete(e.choosers, v)
		}
		e.mu.Unlock()
		if p.Enabled {
			return nil, v.ask(nil, "void 0") // so that page.js sees which input is clicked
		}
		return nil, nil
	case "Page.handleJavaScriptDialog":
		for _, q := range v.pending() {
			if q.blocks() {
				text := p.PromptText
				return nil, v.answer(q, answer{yes: p.Accept, text: text})
			}
		}
		return nil, &cdpError{-32602, "No dialog is showing"}
	case "Page.setDownloadBehavior":
		return nil, e.setDownloads(v, p)
	case "Page.startScreencast":
		return nil, e.startScreencast(v, p)
	case "Page.screencastFrameAck":
		e.mu.Lock()
		if next := e.films[v]; next != nil {
			select {
			case next <- struct{}{}:
			default:
			}
		}
		e.mu.Unlock()
		return nil, nil
	case "Page.stopScreencast":
		e.stopScreencast(v)
		return nil, nil
	case "Page.captureScreenshot":
		return e.screenshot(s, v, p)
	case "Page.getLayoutMetrics":
		var out json.RawMessage
		return &out, v.ask(&out, `(()=>{const e=document.documentElement,s={x:0,y:0,width:e.scrollWidth,height:e.scrollHeight},
c={pageX:scrollX,pageY:scrollY,clientWidth:innerWidth,clientHeight:innerHeight};return {cssContentSize:s,contentSize:s,cssLayoutViewport:c,layoutViewport:c,
cssVisualViewport:{...c,scale:1,offsetX:0,offsetY:0}}})()`)
	case "Runtime.evaluate":
		return v.evaluate(p)
	case "Runtime.callFunctionOn":
		return v.callFunction(p)
	case "Runtime.getProperties":
		var out json.RawMessage
		return &out, v.ask(&out, "GB.properties(GB.object(%s))", p.ObjectID)
	case "Runtime.releaseObject":
		return nil, v.ask(nil, "GB.release(%s)", p.ObjectID)
	case "Runtime.releaseObjectGroup":
		return nil, v.ask(nil, "GB.releaseGroup(%s)", p.ObjectGroup)
	case "DOM.resolveNode":
		return v.result("GB.node("+encode(p.node())+")", p.ObjectGroup, "object")
	case "DOM.describeNode":
		var out object
		if err := v.ask(&out, "GB.describe(GB.node(%s))", p.node()); err != nil {
			return nil, err
		}
		if out["frameId"] != nil {
			out["frameId"] = v.frameOut(out["frameId"])
		} else if place, ok := out["place"].([]any); ok {
			delete(out, "place")
			for _, f := range v.page().frames(300 * time.Millisecond) {
				if f.inner.parent == v && fmt.Sprint(f.inner.path) == fmt.Sprint(place) {
					out["frameId"] = f.target()
				}
			}
		}
		return object{"node": out}, nil
	case "DOM.getBoxModel":
		var out json.RawMessage
		if err := v.ask(&out, "GB.box(GB.node(%s))", p.node()); err != nil {
			return nil, err
		}
		return object{"model": out}, nil
	case "DOM.scrollIntoViewIfNeeded":
		return nil, v.ask(nil, "GB.reveal(GB.node(%s))", p.node())
	case "DOM.focus":
		return nil, v.ask(nil, "GB.node(%s).focus()", p.node())
	case "DOM.getFrameOwner":
		if p.FrameID == v.target() {
			return nil, refuse("Frame with the given id does not have an owner")
		}
		var id int
		for _, f := range v.page().frames(300 * time.Millisecond) {
			if f.target() == p.FrameID {
				return object{"nodeId": 0, "backendNodeId": &id}, f.inner.parent.ask(&id, "GB.nodeId(GB.owner(%s))", f.inner.path)
			}
		}
		if err := v.ask(&id, "GB.nodeId(GB.frame(%s).frameElement)", v.frameIn(p.FrameID)); err != nil {
			return nil, err
		}
		return object{"backendNodeId": id, "nodeId": 0}, nil
	case "DOM.setFileInputFiles":
		return nil, v.setFiles(p)
	case "Accessibility.getFullAXTree":
		var nodes json.RawMessage
		if err := v.ask(&nodes, "GB.accessible(GB.frame(%s))", v.frameIn(p.FrameID)); err != nil {
			return nil, err
		}
		return object{"nodes": nodes}, nil
	case "Input.dispatchMouseEvent":
		return nil, s.cdpMouse(v, p)
	case "Input.dispatchKeyEvent":
		return nil, s.cdpKey(v, p)
	case "Input.insertText":
		if err := s.activate(v.page()); err != nil {
			return nil, err
		}
		return nil, v.insert(p.Text)
	}
	return nil, &cdpError{-32601, fmt.Sprintf("'%s' wasn't found", method)}
}

func encode(value any) string { data, _ := json.Marshal(value); return string(data) }

// ---- code

func (v *view) evaluate(p *cdpParams) (any, error) {
	v.begun(p.Expression)
	code := "(" + p.Expression + "\n)"
	world := fmt.Sprintf("GB.window(%d)", p.ContextID)
	switch {
	case p.Kind == "statements":
		code = fmt.Sprintf("%s.eval(%s)", world, quote(p.Expression))
	case p.ContextID != 0:
		code = fmt.Sprintf("(function(){with(%s)return %s})()", world, code)
	}
	return v.run(code, codeOptions{byValue: p.ReturnByValue, wait: p.AwaitPromise, group: p.ObjectGroup})
}

func (v *view) callFunction(p *cdpParams) (any, error) {
	v.begun(p.FunctionDeclaration)
	arguments := string(p.Arguments)
	if arguments == "" {
		arguments = "[]"
	}
	this := "window"
	if p.ObjectID != "" {
		this = fmt.Sprintf("GB.object(%s)", quote(p.ObjectID))
	} else if p.ExecutionContextID != 0 {
		this = fmt.Sprintf("GB.window(%d)", p.ExecutionContextID)
	}
	function := "(" + p.FunctionDeclaration + "\n)"
	if p.ObjectID != "" { // it belongs to the frame of its object
		function = fmt.Sprintf("(function(o){const w=o?.ownerDocument?.defaultView??o?.defaultView;if(!w||w===window)return %s;with(w)return %s})(%s)", function, function, this)
	} else if p.ExecutionContextID != 0 {
		function = fmt.Sprintf("(function(){with(%s)return %s})()", this, function)
	}
	if p.ObjectID != "" && strings.Contains(function, "scrollIntoView") { // which does not scroll what is around an iframe here
		this = fmt.Sprintf("GB.revealFrame(%s)", this)
	}
	return v.run(fmt.Sprintf("%s.apply(%s,GB.arguments(%s))", function, this, arguments),
		codeOptions{byValue: p.ReturnByValue, wait: p.AwaitPromise, group: p.ObjectGroup})
}

// result runs code for an object to hold on to, and returns it by the name that a command gives it.
func (v *view) result(code, group, name string) (any, error) {
	data, err := v.run(code, codeOptions{group: group})
	if err != nil {
		return nil, err
	}
	var r struct{ Result json.RawMessage }
	json.Unmarshal(data, &r)
	return object{name: r.Result}, nil
}

// ---- pages

func (e *egoSession) frameTree(v *view) (any, error) {
	type tree struct {
		Frame       object  `json:"frame"`
		ChildFrames []*tree `json:"childFrames,omitempty"`
	}
	var t tree
	if err := v.ask(&t, "GB.tree()"); err != nil {
		if errors.Is(err, errLeft) {
			return object{"frameTree": object{"frame": v.mainFrame()}}, nil
		}
		return nil, err
	}
	var rename func(*tree)
	rename = func(t *tree) {
		t.Frame["id"] = v.frameOut(t.Frame["id"])
		if t.Frame["parentId"] != nil {
			t.Frame["parentId"] = v.frameOut(t.Frame["parentId"])
		}
		for _, child := range t.ChildFrames {
			rename(child)
		}
	}
	rename(&t)
	url := t.Frame["url"]
	t.Frame = v.mainFrame()
	t.Frame["url"] = url
	if v.inner != nil {
		t.Frame["parentId"] = v.inner.parent.target()
	}
	return object{"frameTree": t}, nil
}

// navigate answers when the new document is there.
func (e *egoSession) navigate(v *view, url string) (any, error) {
	v.mu.Lock()
	left, from := v.left, v.address
	v.mu.Unlock()
	here, _, _ := strings.Cut(from, "#")
	there, _, within := strings.Cut(url, "#")
	downloads := len(v.hub.downloadList())
	if err := v.load(url); err != nil {
		return nil, err
	}
	if within && here == there {
		time.Sleep(50 * time.Millisecond)
		return object{"frameId": v.target()}, nil
	}
	for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); {
		select {
		case <-left:
			return object{"frameId": v.target(), "loaderId": v.loader()}, nil
		case <-v.hub.done:
			return nil, refuse("the engine ended")
		case <-time.After(50 * time.Millisecond):
			if len(v.hub.downloadList()) > downloads {
				return object{"frameId": v.target(), "errorText": "net::ERR_ABORTED", "isDownload": true}, nil
			}
		}
	}
	return nil, refuse("the page did not come")
}

func (v *view) setFiles(p *cdpParams) error {
	for _, q := range v.pending() {
		if q.kind == "file" {
			err := v.answer(q, answer{yes: true, files: p.Files})
			v.settle()
			for i := 0; i < 15 && !slices.ContainsFunc(v.pending(), (*ask).blocks); i++ { // the page hears of the file a moment later
				time.Sleep(10 * time.Millisecond)
			}
			return err
		}
	}
	files := []object{}
	for _, path := range p.Files {
		data, err := os.ReadFile(path)
		if err != nil {
			return refuse("%v", err)
		}
		if len(data) > 50<<20 {
			return refuse("%s is over 50 MB, so click the input and use the file chooser", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		kind, _, _ := strings.Cut(mime.TypeByExtension(filepath.Ext(path)), ";")
		files = append(files, object{"name": filepath.Base(path), "type": kind, "modified": info.ModTime().UnixMilli(),
			"data": base64.StdEncoding.EncodeToString(data)})
	}
	if p.BackendNodeID == 0 && p.NodeID == 0 && p.ObjectID == "" {
		return v.ask(nil, "GB.setFiles(document.querySelector('input[type=file]')??(()=>{throw new Error('the page has no file input')})(),%s)", files)
	}
	return v.ask(nil, "GB.setFiles(GB.node(%s),%s)", p.node(), files)
}

// ---- input

// finish waits until the page has dealt with an input. A dialog that it opened stops the page, so that ends the wait too.
func (v *view) finish(done chan struct{}) {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		select {
		case <-done:
			return
		case <-time.After(20 * time.Millisecond):
			if slices.ContainsFunc(v.page().pending(), (*ask).blocks) {
				return
			}
		}
	}
}

// settle waits until the page has done what it was sent, or stands still for a dialog.
func (v *view) settle() {
	done := make(chan struct{})
	go func() { v.ask(nil, "void 0"); close(done) }()
	v.finish(done)
}

func (s *space) cdpMouse(v *view, p *cdpParams) error {
	if err := s.activate(v); err != nil {
		return err
	}
	scale := v.cssScale()
	m := mouseEvent{x: int(math.Round(p.X * scale)), y: int(math.Round(p.Y * scale)), clicks: p.ClickCount, modifiers: cdpModifiers(p.Modifiers)}
	button := map[string]uint8{"left": 1, "right": 2, "middle": 4, "back": 8, "forward": 16}[p.Button]
	switch p.Type {
	case "mousePressed":
		m.kind, m.button, m.buttons = mouseDown, button, uint8(p.Buttons)|button
	case "mouseReleased":
		m.kind, m.button, m.buttons = mouseUp, button, uint8(p.Buttons)&^button
	case "mouseMoved":
		m.kind, m.buttons = mouseMove, uint8(p.Buttons)|button
	case "mouseWheel":
		m.kind, m.notches, m.sideways = mouseWheel, p.DeltaY*scale/120, p.DeltaX*scale/120
	default:
		return &cdpError{-32602, "Unexpected event type " + p.Type}
	}
	id := v.nextInput()
	done := v.inputDone(id)
	err := s.as(agent, func(*view) error {
		s.pointer = [2]int{m.x, m.y}
		m.screenX, m.screenY = s.origin[0]+m.x, s.origin[1]+m.y
		return v.sendMouse(id, m)
	})
	if err != nil {
		return err
	}
	v.finish(done)
	v.announcing.Wait()
	return nil
}

func cdpModifiers(bits int) (out uint32) {
	for i, modifier := range []uint32{modAlt, modCtrl, modSuper, modShift} {
		if bits&(1<<i) != 0 {
			out |= modifier
		}
	}
	return out
}

var cdpKeys = map[string]keyEvent{
	"ArrowLeft": named(0x25, 0), "ArrowUp": named(0x26, 0), "ArrowRight": named(0x27, 0), "ArrowDown": named(0x28, 0),
	"Shift": named(0x10, 0), "Control": named(0x11, 0), "Alt": named(0x12, 0), "Meta": named(0x92, 0), "CapsLock": named(0x14, 0),
	" ": named(0x20, ' '), "Space": named(0x20, ' '),
}

func (s *space) cdpKey(v *view, p *cdpParams) error {
	if err := s.activate(v); err != nil {
		return err
	}
	k, ok := namedKeys[p.Key]
	if !ok {
		if k, ok = cdpKeys[p.Key]; !ok {
			char, size := utf8.DecodeRuneInString(p.Key)
			if size == 0 || size != len(p.Key) {
				return refuse("no key %q", p.Key)
			}
			k = keyFor(char)
		}
	}
	k.up, k.modifiers = p.Type == "keyUp", cdpModifiers(p.Modifiers)
	if strings.HasPrefix(p.Code, "Numpad") {
		k.modifiers |= modKeypad
	}
	if p.Type != "keyDown" || p.Text == "" {
		if utf8.RuneCountInString(p.Key) == 1 || k.up {
			k.char = 0
		}
	}
	id := v.nextInput()
	done := v.inputDone(id)
	if err := s.as(agent, func(*view) error {
		k.repeat = !k.up && s.held[p.Code]
		if s.held == nil || s.heldIn != v {
			s.held, s.heldIn = map[string]bool{}, v
		}
		s.held[p.Code] = !k.up
		return v.sendKey(id, k)
	}); err != nil {
		return err
	}
	v.finish(done)
	return nil
}

// insert puts in text as an input method does, without keys. Editors of their own kind expect to be asked before, and
// may refuse or do it themselves, but the engine does not let them when the text is from an input method.
func (v *view) insert(text string) error {
	var done bool
	if err := v.ask(&done, "GB.insert(%s)", text); err != nil || done {
		return err
	}
	// The engine loses it if it has not heard yet which page has the focus, so it goes again if the page never got it.
	for range 2 {
		err := v.page().send("view_commit_text_from_input_method", func(e *encoder) { e.utf16(text); e.i32(0); e.i32(0) })
		if err != nil {
			return err
		}
		for range 10 {
			answered := make(chan struct{})
			var typed bool
			var failed error
			go func() { failed = v.ask(&typed, "GB.typed()"); close(answered) }()
			v.finish(answered)
			select {
			case <-answered:
			default: // it stands still for a dialog
				return nil
			}
			if typed || failed != nil { // or it left for another page
				return nil
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	return nil
}

// ---- pictures

func (e *egoSession) screenshot(s *space, v *view, p *cdpParams) (any, error) {
	if err := s.activate(v); err != nil {
		return nil, err
	}
	var at struct{ X, Y, W, H float64 }
	settle := `new Promise(r=>{const t=setTimeout(r,500);requestAnimationFrame(()=>requestAnimationFrame(()=>{clearTimeout(t);r()}))})`
	if _, err := v.run(settle, codeOptions{wait: true, byValue: true}); err != nil {
		return nil, err
	}
	if err := v.ask(&at, "({X:scrollX,Y:scrollY,W:innerWidth,H:innerHeight})"); err != nil {
		return nil, err
	}
	width, height, density := v.dimensions()
	scale := v.cssScale()
	clip := struct{ X, Y, Width, Height, Scale float64 }{at.X, at.Y, at.W, at.H, 1}
	if p.Clip != nil {
		clip = *p.Clip
	}
	if clip.Scale == 0 {
		clip.Scale = 1
	}
	if clip.Height > at.H+1 || clip.Width > at.W+1 { // more than shows, so make the page that large for a moment
		w, h := max(width, int(math.Ceil((clip.X+clip.Width)*scale))), min(16000, max(height, int(math.Ceil((clip.Y+clip.Height)*scale))))
		v.resize(w, h, density)
		defer v.ask(nil, "scrollTo(...%s)", []float64{at.X, at.Y})
		defer v.resize(width, height, density)
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
			if f := v.frame(); f != nil && f.Rect.Dx() == w && f.Rect.Dy() == h {
				break
			}
		}
		v.run(settle, codeOptions{wait: true, byValue: true})
		at.X, at.Y = 0, 0
	}
	time.Sleep(40 * time.Millisecond) // for the frame to get here
	frame := v.frame()
	if frame == nil {
		return nil, refuse("Unable to capture screenshot")
	}
	area := image.Rect(int(math.Round((clip.X-at.X)*scale)), int(math.Round((clip.Y-at.Y)*scale)),
		int(math.Round((clip.X-at.X+clip.Width)*scale)), int(math.Round((clip.Y-at.Y+clip.Height)*scale))).Intersect(frame.Rect)
	if area.Empty() {
		return nil, refuse("Unable to capture screenshot")
	}
	var picture image.Image = frame.SubImage(area)
	if clip.Scale != 1 {
		small := image.NewRGBA(image.Rect(0, 0, int(math.Round(float64(area.Dx())*clip.Scale)), int(math.Round(float64(area.Dy())*clip.Scale))))
		draw.CatmullRom.Scale(small, small.Rect, frame, area, draw.Src, nil)
		picture = small
	}
	return object{"data": p.encodeImage(picture)}, nil
}

func (p *cdpParams) encodeImage(picture image.Image) []byte {
	var out bytes.Buffer
	if p.Format == "jpeg" {
		if p.Quality == 0 {
			p.Quality = 80
		}
		jpeg.Encode(&out, picture, &jpeg.Options{Quality: p.Quality})
	} else {
		png.Encode(&out, picture)
	}
	return out.Bytes()
}

// startScreencast sends each new picture of the page, once the script has taken the one before.
func (e *egoSession) startScreencast(v *view, p *cdpParams) error {
	e.stopScreencast(v)
	next := make(chan struct{}, 1)
	e.mu.Lock()
	e.films[v] = next
	e.mu.Unlock()
	go func() {
		var last *image.RGBA
		for number := 1; ; number++ {
			frame := v.frame()
			for ; frame == nil || frame == last; frame = v.frame() {
				select {
				case <-v.hub.done:
					return
				case <-time.After(15 * time.Millisecond):
				}
				if !e.filming(v, next) {
					return
				}
			}
			last = frame
			size, factor := frame.Rect.Size(), 1.0
			if p.MaxWidth > 0 {
				factor = min(factor, float64(p.MaxWidth)/float64(size.X))
			}
			if p.MaxHeight > 0 {
				factor = min(factor, float64(p.MaxHeight)/float64(size.Y))
			}
			small := image.NewRGBA(image.Rect(0, 0, int(float64(size.X)*factor), int(float64(size.Y)*factor)))
			draw.ApproxBiLinear.Scale(small, small.Rect, frame, frame.Rect, draw.Src, nil)
			scale := v.cssScale()
			e.emit(v, "Page.screencastFrame", object{"data": p.encodeImage(small), "sessionId": number, "metadata": object{
				"offsetTop": 0, "pageScaleFactor": 1, "deviceWidth": float64(size.X) / scale, "deviceHeight": float64(size.Y) / scale,
				"scrollOffsetX": 0, "scrollOffsetY": 0, "timestamp": float64(time.Now().UnixMilli()) / 1000}})
			if _, more := <-next; !more {
				return
			}
		}
	}()
	return nil
}

func (e *egoSession) filming(v *view, film chan struct{}) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.films[v] == film
}

func (e *egoSession) stopScreencast(v *view) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if film := e.films[v]; film != nil {
		close(film)
		delete(e.films, v)
	}
}

// ---- downloads

// egoDownload is one that the agent's work began. The engine saves it in the downloads folder, without asking, so it is
// moved to where the SDK wants it once it is complete.
type egoDownload struct {
	view *view
	id   uint64
	to   string
}

func (e *egoSession) setDownloads(v *view, p *cdpParams) error {
	e.mu.Lock()
	e.folder = ""
	if p.Behavior == "allowAndName" || p.Behavior == "allow" {
		e.folder = p.DownloadPath
	}
	e.mu.Unlock()
	v.hub.watchDownloads(e, func(d *download) { e.downloaded(v.hub, d) })
	return nil
}

// downloader is the tab that asked for a download, or else the one that the agent used last, as the engine does not say.
func (e *egoSession) downloader(h *hub, url string) (last *view) {
	tab := h.tools.whoAsked(url)
	for v := range e.attached {
		if v.hub == h && v.id == tab {
			return v
		}
		if v.hub == h && time.Since(v.lastTouched()) < time.Minute && (last == nil || v.lastTouched().After(last.lastTouched())) {
			last = v
		}
	}
	return last
}

func (e *egoSession) downloaded(h *hub, d *download) {
	e.mu.Lock()
	var id string
	for name, f := range e.files {
		if f.view.hub == h && f.id == d.id {
			id = name
		}
	}
	begins := id == ""
	if begins {
		v := e.downloader(h, d.url)
		if v == nil || e.folder == "" || d.status > 1 && d.id == 0 {
			e.mu.Unlock()
			return
		}
		id = strings.ToLower(rand.Text())
		e.files[id] = &egoDownload{view: v, id: d.id, to: filepath.Join(e.folder, id)}
	}
	f := *e.files[id]
	e.mu.Unlock()
	if begins {
		e.emit(f.view, "Page.downloadWillBegin", object{"frameId": f.view.target(), "guid": id, "url": d.url, "suggestedFilename": filepath.Base(d.path)})
	}
	state := [...]string{"inProgress", "inProgress", "completed", "canceled", "canceled"}[min(d.status, 4)]
	if state == "completed" {
		if err := move(d.path, f.to); err != nil {
			log.Print("moving a download: ", err)
			state = "canceled"
		}
	}
	e.emit(f.view, "Page.downloadProgress", object{"guid": id, "totalBytes": d.total, "receivedBytes": d.done, "state": state})
}

// move puts a file elsewhere, where it appears only when all of it is there.
func move(from, to string) error {
	if os.Rename(from, to) == nil {
		return nil
	}
	data, err := os.Open(from) // it is on another disk
	if err != nil {
		return err
	}
	defer data.Close()
	partly, err := os.Create(to + ".part")
	if err != nil {
		return err
	}
	_, err = io.Copy(partly, data)
	if err = errors.Join(err, partly.Close()); err != nil {
		os.Remove(partly.Name())
		return err
	}
	return errors.Join(os.Rename(partly.Name(), to), os.Remove(from))
}

func (e *egoSession) cancelDownload(id string) error {
	e.mu.Lock()
	f := e.files[id]
	e.mu.Unlock()
	if f == nil {
		return refuse("No download item found for the given GUID")
	}
	return f.view.hub.cancelDownload(f.id)
}

// ---- network

// watched sees to it that DevTools follows the tab.
func (v *view) watched() error {
	v.evaluating.Lock()
	defer v.evaluating.Unlock()
	if v.watcher == "" {
		watcher, err := v.hub.tools.watch(v.id)
		if err != nil {
			return err
		}
		v.watcher = watcher
	}
	return nil
}

func (e *egoSession) watchNetwork(v *view) error {
	if err := v.watched(); err != nil {
		return err
	}
	v.hub.tools.watchNetwork(v.id, networkKey{e, v}, func(event string, r networkRequest) {
		id := strconv.FormatInt(r.id, 10)
		if event != "Network.requestWillBeSent" {
			e.emit(v, event, object{"requestId": id, "timestamp": float64(time.Now().UnixMilli()) / 1000})
			return
		}
		e.emit(v, event, object{"requestId": id, "loaderId": v.loader(), "frameId": v.target(), "documentURL": v.url(),
			"timestamp": float64(time.Now().UnixMilli()) / 1000, "request": object{"url": r.url, "method": r.method}})
	})
	return nil
}

type networkKey struct {
	session *egoSession
	view    *view
}
