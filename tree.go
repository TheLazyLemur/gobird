package main

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// node is an element or a text of a page, from the tree that Ladybird makes for screen readers.
type node struct {
	id, parent                      int64
	children                        []int64
	role, name, value, url, display string
	bounds                          image.Rectangle // in CSS pixels, from the top left of what is visible
	level                           int
	focused, disabled, selected     bool
	checked, expanded, pressed      uint8
	editable, password, readOnly    bool
	required, invalid               bool
}

func (d *decoder) ids() []int64 {
	out := make([]int64, 0, 8)
	for range d.u32() {
		if d.err != nil {
			break
		}
		out = append(out, int64(d.u64()))
	}
	return out
}

func (d *decoder) node() *node {
	n := &node{id: int64(d.u64()), parent: int64(d.u64()), children: d.ids()}
	n.role, n.name = d.utf16(), d.str()
	n.display = d.utf16()
	x, y := d.i32(), d.i32()
	n.bounds = image.Rect(x, y, x+d.i32(), y+d.i32())
	n.focused, n.disabled = d.bool(), d.bool()
	n.level = d.i32()
	d.i32() // hierarchical level
	n.selected = d.bool()
	n.checked, n.expanded = d.u8(), d.u8()
	n.editable, _, n.password, n.readOnly = d.bool(), d.bool(), d.bool(), d.bool()
	n.required, n.invalid, _ = d.bool(), d.bool(), d.bool()
	n.pressed = d.u8()
	d.bool()      // visited
	d.take(3 * 4) // caret and selection
	if d.bool() {
		d.nodeDetails(n)
	}
	if d.bool() { // text style
		for range 7 {
			d.str()
		}
	}
	if d.bool() { // where each character is
		d.take(4 * int(d.u32()))
		d.take(4 * int(d.u32()))
	}
	return n
}

func (d *decoder) nodeDetails(n *node) {
	d.str() // description
	n.value = d.str()
	if d.bool() {
		d.take(8) // selection
	}
	d.take(8) // origin of the text
	n.url = d.str()
	for range 3 { // language, live, key binding
		d.str()
	}
	d.take(6*4 + 8) // place in a table
	d.str()
	d.ids()
	d.ids()
	for range 4 { // numbers of a slider
		if d.bool() {
			d.take(8)
		}
	}
}

type tree struct {
	nodes []*node
	byID  map[int64]*node
}

func (d *decoder) tree() (*tree, error) {
	if !d.bool() {
		return nil, errors.New("the page has no tree")
	}
	size, fd := int(d.u64()), d.fd()
	if d.err != nil {
		return nil, d.err
	}
	data := make([]byte, size)
	_, err := unix.Pread(fd, data, 0)
	unix.Close(fd)
	if err != nil {
		return nil, err
	}
	inner := &decoder{data: data}
	t := &tree{byID: map[int64]*node{}}
	for range inner.u32() {
		n := inner.node()
		if inner.err != nil {
			return nil, fmt.Errorf("node %d of the tree: %w", len(t.nodes), inner.err)
		}
		// Parents come first, and bounds are relative to them.
		if parent := t.byID[n.parent]; parent != nil {
			if n.bounds == (image.Rectangle{}) {
				n.bounds = image.Rectangle{Min: parent.bounds.Min, Max: parent.bounds.Min}
			} else {
				n.bounds = n.bounds.Add(parent.bounds.Min)
			}
		}
		t.nodes, t.byID[n.id] = append(t.nodes, n), n
	}
	return t, nil
}

// readTree asks the page for its tree as it is now.
func (v *view) readTree() (*tree, error) {
	answer := make(chan *tree, 1)
	v.mu.Lock()
	v.readers = append(v.readers, answer)
	v.mu.Unlock()
	if err := v.send("view_request_accessibility_tree", func(*encoder) {}); err != nil {
		return nil, err
	}
	select {
	case t := <-answer:
		return t, nil
	case <-time.After(10 * time.Second):
		return nil, errors.New("the page did not answer in 10 s")
	}
}

// ref gives an element a number for the agent to use, the same one at each reading.
func (v *view) ref(id int64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.refs == nil {
		v.refs = map[int64]int{}
	}
	if v.refs[id] == 0 {
		v.refs[id] = len(v.refs) + 1
	}
	return v.refs[id]
}

// find looks up an element by its number, as it is on the page now.
func (v *view) find(ref int) (*node, error) {
	t, err := v.readTree()
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for id, r := range v.refs {
		if r == ref && t.byID[id] != nil {
			return t.byID[id], nil
		}
	}
	return nil, fmt.Errorf("no element %d on this page now, so read it again", ref)
}

// viewport is the part of the page that shows, in the units of its elements.
func (v *view) viewport() image.Rectangle {
	w, h, _ := v.dimensions()
	scale := v.cssScale()
	return image.Rect(0, 0, int(float64(w)/scale), int(float64(h)/scale))
}

// reveal scrolls an element into view and returns its middle, in pixels of the page.
func (v *view) reveal(ref int) (x, y int, err error) {
	n, err := v.find(ref)
	if err != nil {
		return 0, 0, err
	}
	if !n.bounds.In(v.viewport()) {
		v.send("view_perform_accessibility_action", func(e *encoder) {
			e.u64(uint64(n.id))
			e.str("scroll_into_view")
			e.u8(0) // no value
		})
		time.Sleep(150 * time.Millisecond)
		if n, err = v.find(ref); err != nil {
			return 0, 0, err
		}
	}
	shown := n.bounds.Intersect(v.viewport())
	if shown.Empty() {
		return 0, 0, fmt.Errorf("element %d has nothing visible to act on", ref)
	}
	scale := v.cssScale()
	return int(float64(shown.Min.X+shown.Max.X) / 2 * scale), int(float64(shown.Min.Y+shown.Max.Y) / 2 * scale), nil
}

var controls = map[string]bool{"button": true, "link": true, "textbox": true, "searchbox": true, "checkbox": true, "radio": true,
	"combobox": true, "listbox": true, "option": true, "menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "tab": true,
	"treeitem": true, "slider": true, "spinbutton": true, "switch": true, "iframe": true}

// Roles that say no more than what is in them does.
var plainRoles = map[string]bool{"": true, "generic": true, "none": true, "presentation": true, "document": true, "paragraph": true,
	"text leaf": true, "strong": true, "emphasis": true, "LabelText": true, "label": true, "group": true,
	"table": true, "rowgroup": true, "row": true, "cell": true, "gridcell": true, "columnheader": true, "rowheader": true,
	"list": true, "listitem": true, "article": true}

// writer turns a tree into indented lines, with the text between two controls on one.
type writer struct {
	view  *view
	tree  *tree
	shown image.Rectangle // what to write, or empty for all
	out   strings.Builder
	text  strings.Builder
	left  int
}

func (v *view) read(all bool) (string, error) {
	t, err := v.readTree()
	if err != nil {
		return "", err
	}
	if len(t.nodes) == 0 {
		return "", errors.New("the page is empty")
	}
	w := &writer{view: v, tree: t}
	if !all {
		w.shown = v.viewport()
	}
	fmt.Fprintf(&w.out, "%s\n%s\n\n", v.title(), v.url())
	w.node(t.nodes[0], 0)
	w.flush(0)
	if w.left > 0 {
		fmt.Fprintf(&w.out, "\n(%d more controls out of view: scroll, or use \"read all\")\n", w.left)
	}
	return strings.TrimRight(w.out.String(), "\n"), nil
}

func (w *writer) flush(depth int) {
	if text := strings.Join(strings.Fields(w.text.String()), " "); text != "" {
		fmt.Fprintf(&w.out, "%s%s\n", strings.Repeat("  ", depth), text)
	}
	w.text.Reset()
}

func (w *writer) node(n *node, depth int) {
	control := controls[n.role] || n.editable || n.password
	outside := w.shown != (image.Rectangle{}) && !n.bounds.Overlaps(w.shown)
	if n.role == "text leaf" {
		if !outside {
			w.text.WriteString(n.name)
		}
		return
	}
	inline := strings.HasPrefix(n.display, "inline") && !control
	if !inline {
		w.flush(depth)
		defer func(depth int) { w.flush(depth) }(depth)
	}
	switch {
	case control && outside:
		w.left++
		return
	case control || !plainRoles[n.role] && n.name != "" && !outside:
		w.flush(depth)
		fmt.Fprintf(&w.out, "%s%s\n", strings.Repeat("  ", depth), w.describe(n, control))
		if w.saysItAll(n) {
			return
		}
		depth++
		defer w.flush(depth)
	}
	for _, id := range n.children {
		if child := w.tree.byID[id]; child != nil {
			w.node(child, depth)
		}
	}
}

// saysItAll is whether the name of an element already has the text that is in it.
func (w *writer) saysItAll(n *node) bool {
	return n.name != "" && (controls[n.role] || n.role == "heading" || n.role == "image" || n.role == "img") && !w.hasControls(n)
}

func (w *writer) hasControls(n *node) bool {
	for _, id := range n.children {
		child := w.tree.byID[id]
		if child != nil && (controls[child.role] || child.editable || w.hasControls(child)) {
			return true
		}
	}
	return false
}

// shorten leaves out what a link has in common with the page it is on, and the tail of a long one.
func (w *writer) shorten(url string) string {
	if page, _, _ := strings.Cut(w.view.url(), "#"); strings.HasPrefix(url, page+"#") {
		return url[len(page):]
	}
	if parts := strings.SplitAfterN(w.view.url(), "/", 4); len(parts) == 4 {
		if path, same := strings.CutPrefix(url, parts[0]+parts[1]+parts[2]); same {
			url = "/" + path
		}
	}
	if runes := []rune(url); len(runes) > 80 {
		return string(runes[:77]) + "..."
	}
	return url
}

func (w *writer) describe(n *node, control bool) string {
	var s strings.Builder
	if control {
		fmt.Fprintf(&s, "[%d] ", w.view.ref(n.id))
	}
	role := n.role
	switch {
	case n.password:
		role = "password"
	case role == "":
		role = "textbox"
	}
	s.WriteString(role)
	if n.role == "heading" && n.level > 0 {
		fmt.Fprintf(&s, " %d", n.level)
	}
	if name := strings.Join(strings.Fields(n.name), " "); name != "" {
		fmt.Fprintf(&s, " %q", name)
	}
	if n.value != "" && !n.password {
		fmt.Fprintf(&s, " value=%q", n.value)
	}
	if n.password && n.value != "" {
		s.WriteString(" (filled in)")
	}
	for _, state := range []struct {
		is   bool
		name string
	}{{n.checked == 2, "checked"}, {n.checked == 3, "partly checked"}, {n.expanded == 1, "collapsed"}, {n.expanded == 2, "expanded"},
		{n.pressed == 2, "pressed"}, {n.selected, "selected"}, {n.focused, "focused"}, {n.disabled, "disabled"}, {n.readOnly, "read-only"},
		{n.required, "required"}, {n.invalid, "invalid"}, {n.role == "iframe", "contents not readable, so use shot and click X Y"}} {
		if state.is {
			fmt.Fprintf(&s, " (%s)", state.name)
		}
	}
	if n.role == "link" && n.url != "" {
		s.WriteString(" -> " + w.shorten(n.url))
	}
	return s.String()
}
