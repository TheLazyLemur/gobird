package main

import (
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/unix"
)

// These come from Ladybird 2026.52.0 and must match the installed version.
var (
	//go:embed protocol/HubServer.ipc
	serverSource string
	//go:embed protocol/HubClient.ipc
	clientSource string

	toHub   = parseProtocol("HubServer", serverSource)
	fromHub = parseProtocol("HubClient", clientSource)
)

const hubPath = "/opt/ladybird/libexec/ladybird-hub"

// clipboard is the one of the desktop. An answer may come later, and on another goroutine.
type clipboard interface {
	read(answer func(string))
	write(text string)
}

type screenSize struct{ w, h int }

// hub is one running Ladybird engine, which has one profile.
type hub struct {
	conn    *conn
	process *exec.Cmd
	replies chan message
	calling sync.Mutex
	done    chan struct{}

	changed chan struct{} // a view has a new frame, title or URL
	started sync.Once
	clip    clipboard

	mu    sync.Mutex
	views map[uint64]*view
}

func startHub(profilePath string, changed chan struct{}, clip clipboard) (*hub, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	ours, theirs := os.NewFile(uintptr(fds[0]), "hub"), os.NewFile(uintptr(fds[1]), "ipc")
	defer theirs.Close()
	socket, err := net.FileConn(ours)
	ours.Close()
	if err != nil {
		return nil, err
	}
	var info encoder
	encodeUIInfo(&info)
	cmd := exec.Command(hubPath, "--profile-path="+profilePath,
		"--ui-info="+hex.EncodeToString(info.data), fmt.Sprintf("--ui-pid=%d", os.Getpid()))
	cmd.Env = append(os.Environ(), "INHERITED_HANDLES=ipc:socket:3")
	cmd.ExtraFiles = []*os.File{theirs}
	cmd.Stderr = os.Stderr
	// Ctrl+C in the terminal must reach only us, as we end the Hub in an orderly way.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	h := &hub{conn: newConn(socket.(*net.UnixConn)), process: cmd, replies: make(chan message, 1),
		done: make(chan struct{}), views: map[uint64]*view{}, changed: changed, clip: clip}
	go h.read()
	if _, err := h.call("initialize", &encoder{}); err != nil {
		h.close()
		return nil, err
	}
	return h, nil
}

func encodeUIInfo(e *encoder) {
	e.zeros(4 + 1 + 1)     // browser_shortcuts, ui_font_family, system_font_family
	e.u32(0)               // interface_color_scheme: Auto
	e.zeros(6 + 3 + 6 + 5) // capabilities, authorisations, supports_*, scroll and contrast preferences
	e.u32(1)               // preferred_languages
	e.str("en-GB")         //
	e.zeros(1 + 1 + 4)     // GPU device, render node, format modifiers
}

// close lets the Hub save the profile, cookies included, before it returns.
func (h *hub) close() error {
	h.conn.CloseWrite()
	h.conn.Close()
	ended := make(chan error, 1)
	go func() { ended <- h.process.Wait() }()
	select {
	case err := <-ended:
		return err
	case <-time.After(15 * time.Second):
		h.process.Process.Kill()
		return errors.New("the Hub did not end in 15 s, so it was killed")
	}
}

func begin(name string) *encoder {
	id, ok := toHub.ids[name]
	if !ok {
		panic("no such Hub message: " + name)
	}
	e := &encoder{}
	e.u32(toHub.magic)
	e.u32(uint32(id))
	return e
}

func (h *hub) call(name string, args *encoder) (*decoder, error) {
	h.calling.Lock()
	defer h.calling.Unlock()
	e := begin(name)
	if err := h.conn.send(append(e.data, args.data...), args.fds); err != nil {
		return nil, err
	}
	select {
	case m := <-h.replies:
		d := &decoder{data: m.data, fds: m.fds}
		d.u32()
		if got := int32(d.u32()); got != toHub.ids[name]+1 {
			return nil, fmt.Errorf("%s got the reply %q", name, toHub.names[got])
		}
		return d, nil
	case <-h.done:
		return nil, fmt.Errorf("the Hub ended during %s", name)
	case <-time.After(20 * time.Second):
		return nil, fmt.Errorf("%s timed out", name)
	}
}

func (h *hub) read() {
	defer close(h.done)
	for {
		m, err := h.conn.receive()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				log.Print("Hub connection: ", err)
			}
			return
		}
		d := &decoder{data: m.data, fds: m.fds}
		if d.u32() == toHub.magic {
			h.replies <- m
			continue
		}
		h.handle(fromHub.names[int32(d.u32())], d)
		if d.err != nil {
			log.Print("decoding: ", d.err)
		}
		closeAll(d.fds)
	}
}

func (h *hub) handle(name string, d *decoder) {
	switch name {
	case "app_set_clipboard_text":
		if text := d.str(); d.i32() == 0 { // not the X11 selection
			h.clip.write(text)
		}
		return
	case "app_insert_clipboard_item":
		if text, ok := plainText(d); ok {
			h.clip.write(text)
		}
		return
	case "app_read_clipboard_item":
		request := d.u64()
		h.clip.read(func(text string) {
			e := begin("answer_clipboard_item")
			e.u64(request)
			e.u32(1)
			e.str("text/plain")
			e.u8(0) // text rather than a file
			e.str(text)
			h.conn.send(e.data, nil)
		})
		return
	case "app_read_clipboard_text":
		request := d.u64()
		h.clip.read(func(text string) {
			e := begin("answer_clipboard_text")
			e.u64(request)
			e.utf16(text)
			h.conn.send(e.data, nil)
		})
		return
	}
	if !strings.HasPrefix(name, "view_") {
		return
	}
	id := d.u64()
	h.mu.Lock()
	v := h.views[id]
	h.mu.Unlock()
	if v == nil {
		if name == "view_present_backing_store" {
			page := d.u64()
			h.release(page, d.i32())
		}
		return
	}
	// These reach into the Space, so they run without the lock of the view.
	switch name {
	case "view_open_new_view":
		if v.opened != nil {
			width, height, scale := v.dimensions()
			v.opened(h.adopt(d.u64(), width, height, scale))
		}
	case "view_close":
		if v.closed != nil {
			v.closed()
		}
	default:
		v.handle(name, d)
	}
}

// plainText finds the text among the forms that a clipboard item comes in.
func plainText(d *decoder) (string, bool) {
	for range d.u32() {
		kind, isFile := d.str(), d.u8() != 0
		if isFile || d.err != nil {
			return "", false
		}
		if text := d.str(); kind == "text/plain" {
			return text, true
		}
	}
	return "", false
}

func (h *hub) release(page uint64, bitmap int) {
	e := begin("release_backing_store")
	e.u64(page)
	e.i32(bitmap)
	h.conn.send(e.data, nil)
}

func (h *hub) newView(w, height int, scale float64, screen screenSize) (*view, error) {
	theme, err := memfd(lightTheme())
	if err != nil {
		return nil, err
	}
	e := &encoder{fds: []int{theme}}
	e.u8(0) // is_private
	e.f64(scale)
	e.f64(60)  // maximum_frames_per_second
	e.zeros(2) // display_id, high_dynamic_range_headroom
	e.bool(true)
	e.u64(uint64(len(lightTheme())))
	e.bool(true) // screen_rects: all of the screen, then what is available of it
	for range 2 {
		e.u32(1)
		e.zeros(8)
		e.i32(screen.w)
		e.i32(screen.h)
	}
	e.u32(0)
	e.zeros(3)   // owner_view_id, page_host_id, websites_prefer_dark
	e.bool(true) // is_tab
	d, err := h.call("create_view", e)
	if err != nil {
		return nil, err
	}
	id := d.u64()
	if id == 0 {
		return nil, errors.New("the Hub made no view")
	}
	v := h.adopt(id, w, height, scale)
	h.started.Do(func() { h.conn.send(begin("ui_did_start").data, nil) })
	return v, nil
}

func (h *hub) adopt(id uint64, width, height int, scale float64) *view {
	v := &view{hub: h, id: id, images: map[int]*sharedImage{}}
	h.mu.Lock()
	h.views[id] = v
	h.mu.Unlock()
	v.send("view_set_presents_from_cpu_memory", func(e *encoder) { e.bool(true) })
	v.resize(width, height, scale)
	return v
}

// lightTheme is Gfx::SystemTheme: a colour for each role, then the flags, one of which says it is dark.
func lightTheme() []byte {
	const roles, black, white = 37, 0xff000000, 0xffffffff
	set := map[int]uint32{1: 0xffab6e4a, 2: white, 6: 0xffd4d0c8, 8: white, 13: 0xff606060, 14: 0xff84351a,
		15: 0xff3daee9, 16: 0xff0000ff, 18: 0xff808080, 20: 0xff84351a, 31: 0xff808080, 32: 0xffffffe1, 34: white, 35: 0xffd4d0c8}
	var e encoder
	for role := range roles {
		colour, ok := set[role]
		if !ok {
			colour = black
		}
		e.u32(colour)
	}
	e.zeros(4)
	return e.data
}

func utf16String(units []uint16) string { return string(utf16.Decode(units)) }
