package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type option struct {
	id       uint32
	label    string
	disabled bool
	selected bool
	heading  bool // rather than something to choose
}

// ask is what a page wants an answer to: a dialog, a dropdown, a file, a permission.
type ask struct {
	kind     string
	message  string
	value    string // to start with
	id       uint64
	options  []option
	at       [4]int // of a dropdown on the page: x, y, width, height
	multiple bool   // files
	editable bool   // what a menu is for
	accepted bool   // once it is answered
}

// blocks is whether the page stands still until it has its answer.
func (q *ask) blocks() bool {
	return slices.Contains([]string{"alert", "confirm", "prompt", "leave"}, q.kind)
}

func (q *ask) String() string {
	s := q.kind
	if q.message != "" {
		s += fmt.Sprintf(" %q", q.message)
	}
	if q.value != "" {
		s += fmt.Sprintf(" value=%q", q.value)
	}
	return s
}

var permissions = [...]string{"camera", "location", "microphone", "notifications"}

// decodeAsk returns nil for messages that are no question.
func decodeAsk(name string, d *decoder) *ask {
	q := &ask{}
	switch name {
	case "view_request_alert":
		q.kind, q.message = "alert", d.utf16()
	case "view_request_confirm":
		q.kind, q.message = "confirm", d.utf16()
	case "view_request_prompt":
		q.kind, q.message, q.value = "prompt", d.utf16(), d.utf16()
	case "view_request_before_unload":
		q.kind, q.id, q.message = "leave", d.u64(), "Leave this page? What you entered may be lost."
	case "view_request_paste_confirmation":
		q.kind, q.id, q.message = "paste", d.u64(), "Let this page read the clipboard?"
	case "view_request_permission":
		q.kind, q.id = "permission", d.u64()
		if n := int(d.u8()); n < len(permissions) {
			q.message = permissions[n]
		}
	case "view_request_authentication":
		q.kind, q.id, q.message = "sign-in", d.u64(), d.str()
	case "view_request_color_picker":
		q.kind, q.value = "colour", fmt.Sprintf("#%06x", d.u32()&0xffffff)
	case "view_request_date_picker":
		q.kind, q.message, q.value = "date", d.utf16(), d.utf16()
	case "view_request_file_picker":
		q.kind = "file"
		for range d.u32() {
			if d.u8() == 0 {
				d.i32()
			} else {
				q.message = strings.TrimSpace(q.message + " " + d.utf16())
			}
		}
		q.multiple = d.i32() != 0
	case "view_request_context_menu":
		q.kind = "menu"
		d.u8() // what of
		q.at = [4]int{d.i32(), d.i32()}
		q.editable = d.bool()
		if d.bool() {
			q.message = d.str() // the selected text
		}
		if d.bool() { // a word to look up, whose fields we do not read, so there is no link either
			return q
		}
		d.i32()
		d.i32()
		if d.bool() {
			d.utf16() // a misspelt word
		}
		for range d.u32() {
			d.utf16()
		}
		d.bool()
		d.bool()
		if d.bool() {
			q.value = d.str() // the URL of the link
		}
	case "view_request_select_dropdown":
		q.kind, q.id = "dropdown", d.u64()
		for i := range q.at {
			q.at[i] = d.i32()
		}
		d.u32() // font size
		choice := func() option {
			o := option{id: d.u32(), label: d.utf16()}
			d.utf16() // its value
			o.selected, o.disabled = d.bool(), d.bool()
			return o
		}
		for range d.u32() {
			switch d.u8() {
			case 0:
				q.options = append(q.options, choice())
			case 1:
				q.options = append(q.options, option{label: d.utf16(), heading: true})
				for range d.u32() {
					q.options = append(q.options, choice())
				}
			case 3: // a suggestion of a text field
				o := option{id: d.u32(), label: d.utf16()}
				d.utf16()
				d.bool()
				q.options = append(q.options, o)
			}
			if d.err != nil {
				return nil
			}
		}
	default:
		return nil
	}
	return q
}

type answer struct {
	yes   bool
	text  string // the user name, if it is a sign-in
	other string // its password
	files []string
	id    uint32 // of the option
}

func (v *view) pending() []*ask { v.mu.Lock(); defer v.mu.Unlock(); return slices.Clone(v.asks) }

// dropAsks forgets the questions of a kind, or all of them.
func (v *view) dropAsks(kind string) {
	v.asks = slices.DeleteFunc(v.asks, func(q *ask) bool { return kind == "" || q.kind == kind })
}

func (v *view) dropMenu() { v.mu.Lock(); defer v.mu.Unlock(); v.dropAsks("menu") }

func (v *view) answer(q *ask, a answer) error {
	name := ""
	var fields func(*encoder)
	text := func(e *encoder) {
		if e.bool(a.yes); a.yes {
			e.utf16(a.text)
		}
	}
	switch q.kind {
	case "alert":
		name, fields = "view_alert_closed", func(*encoder) {}
	case "confirm":
		name, fields = "view_confirm_closed", func(e *encoder) { e.bool(a.yes) }
	case "prompt":
		name, fields = "view_prompt_closed", text
	case "date":
		name, fields = "view_date_picker_closed", text
	case "leave", "paste":
		name, fields = "view_answer", func(e *encoder) { e.u64(q.id); e.bool(a.yes) }
	case "permission":
		name, fields = "view_answer_permission_request", func(e *encoder) {
			e.u64(q.id)
			if a.yes {
				e.u8(0) // always allow
			} else {
				e.u8(3) // dismissed
			}
		}
	case "sign-in":
		name, fields = "view_authentication_closed", func(e *encoder) { e.u64(q.id); text(e); e.utf16(a.other) }
	case "colour":
		colour, err := strconv.ParseUint(strings.TrimPrefix(a.text, "#"), 16, 24)
		if a.yes && (err != nil || len(a.text) != 7) {
			return errors.New("a colour looks like #1e78ff")
		}
		name, fields = "view_color_picker_update", func(e *encoder) {
			if e.bool(a.yes); a.yes {
				e.u32(uint32(colour) | 0xff000000)
			}
			e.i32(1) // closed
		}
	case "dropdown":
		name, fields = "view_select_dropdown_closed", func(e *encoder) {
			e.u64(q.id)
			if e.bool(a.yes); a.yes {
				e.u32(a.id)
			}
		}
	case "file":
		if len(a.files) > 1 && !q.multiple {
			return errors.New("the page takes one file")
		}
		var files []*os.File
		for _, path := range a.files {
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a file", path)
			}
			files = append(files, f)
		}
		name, fields = "view_file_picker_closed", func(e *encoder) {
			e.u32(uint32(len(files)))
			for _, f := range files {
				e.utf16(filepath.Base(f.Name()))
				e.u8(0)                        // an open file
				fd, _ := unix.Dup(int(f.Fd())) // as sending closes it
				e.fd(fd)
				info, _ := f.Stat()
				e.bool(true)
				e.u64(uint64(info.ModTime().UnixMilli()))
			}
		}
	}
	if q.kind == "menu" {
		v.dropMenu()
		return nil
	}
	v.mu.Lock()
	index := slices.Index(v.asks, q)
	if index >= 0 {
		v.asks = slices.Delete(v.asks, index, index+1)
	}
	v.mu.Unlock()
	if index < 0 {
		return errors.New("the page no longer asks")
	}
	q.accepted, q.value = a.yes, a.text
	err := v.send(name, fields)
	v.hub.tell(v, "answered", q)
	return err
}

func (s *space) answer(c controller, q *ask, a answer) error {
	if c == agent && a.yes && (q.kind == "permission" || q.kind == "sign-in") {
		return fmt.Errorf("a %s is for the human to give", q.kind)
	}
	return s.as(c, func(v *view) error { return v.answer(q, a) })
}

// dialog answers the oldest question of the page.
func (s *space) dialog(c controller, yes bool, text string) error {
	asks := slices.DeleteFunc(s.tab().pending(), func(q *ask) bool { return q.kind == "menu" })
	if len(asks) == 0 {
		return errors.New("the page asks nothing")
	}
	q := asks[0]
	if text == "" {
		text = q.value
	}
	if q.kind == "dropdown" || q.kind == "file" {
		yes = false // select and upload answer these
	}
	return s.answer(c, q, answer{yes: yes, text: text})
}

// clickFor clicks something that makes the page ask, and returns the question.
func (s *space) clickFor(c controller, ref int, kind string) (*ask, error) {
	if err := s.clickOn(c, ref); err != nil {
		return nil, err
	}
	for range 60 {
		for _, q := range s.tab().pending() {
			if q.kind == kind {
				return q, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("clicking it opened no %s", kind)
}

func (s *space) choose(c controller, ref int, label string) error {
	q, err := s.clickFor(c, ref, "dropdown")
	if err != nil {
		return err
	}
	var labels []string
	for _, o := range q.options {
		if o.heading || o.disabled {
			continue
		}
		if strings.TrimSpace(o.label) == label {
			return s.answer(c, q, answer{yes: true, id: o.id})
		}
		labels = append(labels, fmt.Sprintf("%q", o.label))
	}
	s.answer(c, q, answer{})
	return fmt.Errorf("no %q among %s", label, strings.Join(labels, ", "))
}

// attach gives a file to the picker that is open, or else to the file input of the page.
func (s *space) attach(c controller, path string) error {
	return s.allowedThen(c, func(v *view) error { return v.setFiles(&cdpParams{Files: []string{path}}) })
}

func (s *space) allowedThen(c controller, action func(*view) error) error {
	if err := s.allowed(c); err != nil {
		return err
	}
	return action(s.tab())
}

func (s *space) upload(c controller, ref int, files []string) error {
	for _, path := range files {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	}
	q, err := s.clickFor(c, ref, "file")
	if err != nil {
		return err
	}
	if err = s.answer(c, q, answer{yes: true, files: files}); err != nil {
		s.answer(c, q, answer{})
	}
	return err
}
