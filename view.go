package main

import (
	"encoding/binary"
	"image"
	"log"
	"sync"

	"golang.org/x/sys/unix"
)

type sharedImage struct {
	pixels []byte // BGRA
	w, h   int
}

// view is a tab of the Hub.
type view struct {
	hub    *hub
	id     uint64
	opened func(*view)
	closed func()

	mu      sync.Mutex
	images  map[int]*sharedImage
	front   int
	size    [2]int
	latest  *image.RGBA // never changed once it is here
	cursor  int         // Gfx::StandardCursor
	name    string
	address string
	inputs  uint64
	readers []chan *tree // waiting for the tree of the page
	refs    map[int64]int
	visible bool
	focused bool

	width, height int
	scale         float64
}

func (v *view) send(name string, fields func(*encoder)) error {
	e := begin(name)
	e.u64(v.id)
	fields(e)
	return v.hub.conn.send(e.data, e.fds)
}

func (v *view) resize(w, h int, scale float64) {
	v.mu.Lock()
	v.width, v.height, v.scale = w, h, scale
	v.mu.Unlock()
	v.send("view_set_viewport", func(e *encoder) { e.i32(w); e.i32(h); e.f64(scale) })
	// The window is the page and our own interface around it.
	v.send("view_set_window_size", func(e *encoder) {
		e.i32(int(float64(w)/scale) + sideWidth)
		e.i32(int(float64(h)/scale) + topHeight)
	})
}

func (v *view) copy() error      { return v.send("view_copy_selection", func(*encoder) {}) }
func (v *view) cut() error       { return v.send("view_cut_selection", func(*encoder) {}) }
func (v *view) selectAll() error { return v.send("view_select_all", func(*encoder) {}) }
func (v *view) paste() error     { return v.send("view_paste", func(e *encoder) { e.u8(0) }) }

func (v *view) load(url string) error {
	return v.send("view_load", func(e *encoder) {
		e.bool(true)
		e.str(url)
		e.bool(false) // not a blob
		e.u8(0)       // history behaviour: auto
	})
}

// setActive tells the page whether it can be seen and whether it has the keyboard.
func (v *view) setActive(visible, focused bool) {
	v.mu.Lock()
	seen, focus := v.visible != visible, v.focused != focused
	v.visible, v.focused = visible, focused
	v.mu.Unlock()
	if seen {
		hidden := !visible
		v.send("view_set_system_visibility_state", func(e *encoder) { e.bool(hidden) })
		v.send("view_set_current_tab_of_window", func(e *encoder) { e.bool(visible) })
	}
	if focus {
		v.send("view_set_has_system_focus", func(e *encoder) { e.bool(focused) })
	}
}

func (v *view) destroy() {
	v.hub.mu.Lock()
	delete(v.hub.views, v.id)
	v.hub.mu.Unlock()
	v.send("destroy_view", func(*encoder) {})
	v.mu.Lock()
	v.forgetImages()
	v.mu.Unlock()
}

func (v *view) reload() error { return v.send("view_reload", func(e *encoder) { e.u8(0) }) }

func (v *view) traverse(delta int) error {
	return v.send("view_traverse_the_history_by_delta", func(e *encoder) { e.i32(delta) })
}

func (v *view) handle(name string, d *decoder) {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch name {
	case "view_title_change":
		v.name = d.utf16()
	case "view_cursor_change":
		if d.u8() == 0 { // rather than an image
			v.cursor = d.i32()
		}
	case "view_url_change":
		v.address = d.str()
	case "view_accessibility_tree_received":
		d.u64() // sequence
		t, err := d.tree()
		if err != nil {
			log.Print("reading a page: ", err)
			return
		}
		for _, answer := range v.readers {
			answer <- t
		}
		v.readers = nil
		return
	case "view_install_backing_stores":
		page := d.u64()
		v.forgetImages()
		ids, usable := v.addImages(d)
		if len(ids) > 0 {
			v.front = ids[0]
			if !usable {
				v.hub.release(page, v.front)
			}
		}
		return
	case "view_add_backing_stores":
		v.addImages(d)
		return
	case "view_retire_backing_stores":
		for range d.u32() {
			v.forget(d.i32())
		}
		return
	case "view_clear_backing_stores":
		v.forgetImages()
		return
	case "view_present_backing_store":
		page, bitmap := d.u64(), d.i32()
		if v.images[bitmap] == nil {
			v.hub.release(page, bitmap)
			return
		}
		// The engine may paint into the previous image as soon as it is released.
		v.hub.release(page, v.front)
		v.front, v.size = bitmap, [2]int{d.i32(), d.i32()}
		v.copyFrame()
	default:
		return
	}
	select {
	case v.hub.changed <- struct{}{}:
	default:
	}
}

func (v *view) copyFrame() {
	from := v.images[v.front]
	w, h := min(v.size[0], from.w), min(v.size[1], from.h)
	to := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		in, out := from.pixels[y*from.w*4:][:w*4], to.Pix[y*to.Stride:][:w*4]
		for i := 0; i+4 <= len(in) && i+4 <= len(out); i += 4 {
			bgra := binary.LittleEndian.Uint32(in[i:])
			binary.LittleEndian.PutUint32(out[i:], bgra&0xff00|bgra>>16&0xff|bgra&0xff<<16|0xff000000)
		}
	}
	v.latest = to
}

// addImages refuses images in GPU memory, which the engine sends until it has heard that we want shared memory.
func (v *view) addImages(d *decoder) (ids []int, usable bool) {
	ids = make([]int, d.u32())
	for i := range ids {
		ids[i] = d.i32()
	}
	d.u32()
	for _, id := range ids {
		if d.u8() != 0 {
			return ids, false
		}
		if d.u8() == 0 {
			continue
		}
		fd := d.fd()
		w, h := d.i32(), d.i32()
		d.u32() // format
		d.u32() // alpha type
		if d.err != nil {
			return ids, false
		}
		pixels, err := unix.Mmap(fd, 0, w*h*4, unix.PROT_READ, unix.MAP_SHARED)
		unix.Close(fd)
		if err != nil {
			log.Print("mapping an image: ", err)
			return ids, false
		}
		v.images[id] = &sharedImage{pixels, w, h}
	}
	return ids, true
}

func (v *view) forget(id int) {
	if image := v.images[id]; image != nil {
		unix.Munmap(image.pixels)
		delete(v.images, id)
	}
}

func (v *view) forgetImages() {
	for id := range v.images {
		v.forget(id)
	}
}

func (v *view) dimensions() (int, int, float64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.width, v.height, v.scale
}
func (v *view) title() string      { v.mu.Lock(); defer v.mu.Unlock(); return v.name }
func (v *view) url() string        { v.mu.Lock(); defer v.mu.Unlock(); return v.address }
func (v *view) frame() *image.RGBA { v.mu.Lock(); defer v.mu.Unlock(); return v.latest }
func (v *view) pointer() int       { v.mu.Lock(); defer v.mu.Unlock(); return v.cursor }

func (v *view) nextInput() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.inputs++
	return v.inputs
}

const (
	mouseDown = iota
	mouseUp
	mouseMove
	mouseLeave
	_
	mouseWheel
)

type mouseEvent struct {
	kind             uint8
	x, y             int
	screenX, screenY int
	button, buttons  uint8
	modifiers        uint32
	notches          float64 // of the wheel, down is positive
	sideways         float64
	clicks           int
}

func (v *view) mouse(m mouseEvent) error {
	id := v.nextInput()
	return v.send("view_enqueue_mouse_event", func(e *encoder) {
		e.u64(id)
		e.u8(m.kind)
		e.i32(m.x)
		e.i32(m.y)
		e.i32(m.screenX)
		e.i32(m.screenY)
		e.u8(m.button)
		e.u8(m.buttons)
		e.u32(m.modifiers)
		for range 2 { // the distance, and then 120ths of a notch
			e.f64(m.sideways * 120)
			e.f64(m.notches * 120)
		}
		e.u8(0) // discrete wheel
		e.u8(0) // no gesture
		e.i32(m.clicks)
		e.bool(false)
		e.u64(0)   // id, which the Hub gives
		e.zeros(4) // scrollbar drag, pointer data, gesture mark, locked movement
		e.bool(false)
	})
}

type keyEvent struct {
	up        bool
	key, base uint8 // with Shift applied, and without
	modifiers uint32
	char      rune
}

func (v *view) key(k keyEvent) error {
	id := v.nextInput()
	return v.send("view_enqueue_key_event", func(e *encoder) {
		e.u64(id)
		e.bool(k.up)
		e.u8(k.key)
		e.u32(k.modifiers)
		e.u32(uint32(k.char))
		e.bool(false) // repeat
		e.bool(!k.up && k.char != 0)
		e.bool(false)
		e.zeros(1)
		e.u64(0)
		e.zeros(4 + 1)
		e.u8(k.base)
		e.u8(k.base)
	})
}
