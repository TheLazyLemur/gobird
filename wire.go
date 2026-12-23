package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"regexp"
	"strings"
	"sync"
	"unicode/utf16"

	"golang.org/x/sys/unix"
)

// Ladybird's IPC: messages of (endpoint magic, message id, fields), framed on a Unix socket.

type protocol struct {
	magic uint32
	ids   map[string]int32
	names map[int32]string
}

var messageLine = regexp.MustCompile(`^\s+([a-z_0-9]+)\(.*\)\s*(=>|=\|)`)

func parseProtocol(endpoint, source string) protocol {
	p := protocol{stringHash(endpoint), map[string]int32{}, map[int32]string{}}
	_, body, _ := strings.Cut(source, "endpoint "+endpoint)
	id := int32(0)
	for line := range strings.Lines(body) {
		m := messageLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id++
		p.ids[m[1]], p.names[id] = id, m[1]
		if m[2] == "=>" { // the reply has the next id
			id++
			p.names[id] = m[1] + " reply"
		}
	}
	return p
}

func stringHash(s string) uint32 {
	h := uint32(0)
	for _, c := range []byte(s) {
		h += uint32(c)
		h += h << 10
		h ^= h >> 6
	}
	h += h << 3
	h ^= h >> 11
	return h + h<<15
}

type encoder struct {
	data []byte
	fds  []int
}

func (e *encoder) u8(v uint8)   { e.data = append(e.data, v) }
func (e *encoder) u32(v uint32) { e.data = binary.LittleEndian.AppendUint32(e.data, v) }
func (e *encoder) u64(v uint64) { e.data = binary.LittleEndian.AppendUint64(e.data, v) }
func (e *encoder) i32(v int)    { e.u32(uint32(int32(v))) }
func (e *encoder) f64(v float64) {
	e.u64(math.Float64bits(v))
}
func (e *encoder) bool(v bool) {
	b := uint8(0)
	if v {
		b = 1
	}
	e.u8(b)
}
func (e *encoder) str(s string) {
	e.u32(uint32(len(s)))
	e.data = append(e.data, s...)
}

func (e *encoder) utf16(s string) {
	units := utf16.Encode([]rune(s))
	e.bool(false) // not Latin-1
	e.u32(uint32(len(units)))
	for _, u := range units {
		e.data = binary.LittleEndian.AppendUint16(e.data, u)
	}
}

// zeros stands for absent Optionals, empty Vectors and false bools, whose encodings are all zero bytes.
func (e *encoder) zeros(n int) { e.data = append(e.data, make([]byte, n)...) }

type decoder struct {
	data []byte
	fds  []int
	err  error
}

func (d *decoder) take(n int) []byte {
	if n < 0 || n > len(d.data) {
		d.err = io.ErrUnexpectedEOF
		d.data = nil
		return make([]byte, min(max(n, 8), 64))
	}
	b := d.data[:n]
	d.data = d.data[n:]
	return b
}
func (d *decoder) bool() bool  { return d.u8() != 0 }
func (d *decoder) u8() uint8   { return d.take(1)[0] }
func (d *decoder) u32() uint32 { return binary.LittleEndian.Uint32(d.take(4)) }
func (d *decoder) i32() int    { return int(int32(d.u32())) }
func (d *decoder) u64() uint64 { return binary.LittleEndian.Uint64(d.take(8)) }
func (d *decoder) str() string { return string(d.take(int(d.u32()))) }
func (d *decoder) utf16() string {
	latin1 := d.u8() != 0
	n := int(d.u32())
	var out strings.Builder
	if latin1 {
		for _, c := range d.take(n) {
			out.WriteRune(rune(c))
		}
		return out.String()
	}
	units := make([]uint16, 0, min(n, len(d.data)))
	raw := d.take(2 * n)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(raw[i:]))
	}
	return utf16String(units)
}
func (e *encoder) fd(fd int) { e.fds = append(e.fds, fd) }

func (d *decoder) fd() int {
	if len(d.fds) == 0 {
		d.err = errors.New("message lacks a file")
		return -1
	}
	fd := d.fds[0]
	d.fds = d.fds[1:]
	return fd
}

const (
	headerSize    = 12
	frameInline   = 0
	frameFiles    = 1
	frameShared   = 2
	maxInlineSize = 64 << 10
	maxFiles      = 128
)

type message struct {
	data []byte
	fds  []int
}

type conn struct {
	*net.UnixConn
	writing sync.Mutex
	buffer  []byte
	fds     []int
}

func newConn(c *net.UnixConn) *conn { return &conn{UnixConn: c} }

// send owns the files and closes them.
func (c *conn) send(data []byte, fds []int) error {
	kind, inline := byte(frameInline), data
	if len(data) > maxInlineSize {
		fd, err := memfd(data)
		if err != nil {
			return err
		}
		kind, inline, fds = frameShared, nil, append(fds, fd)
	}
	defer closeAll(fds)
	if len(fds) > maxFiles {
		return errors.New("too many files in a message")
	}
	frame := make([]byte, headerSize, headerSize+len(inline))
	frame[0] = kind
	binary.NativeEndian.PutUint32(frame[4:], uint32(len(data)))
	binary.NativeEndian.PutUint32(frame[8:], uint32(len(fds)))
	frame = append(frame, inline...)
	var rights []byte
	if len(fds) > 0 {
		rights = unix.UnixRights(fds...)
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	n, _, err := c.WriteMsgUnix(frame, rights, nil)
	if err == nil && n < len(frame) {
		_, err = c.Write(frame[n:])
	}
	return err
}

func (c *conn) receive() (message, error) {
	for {
		if m, ok, err := c.nextFrame(); ok || err != nil {
			return m, err
		}
		chunk, control := make([]byte, 64<<10), make([]byte, unix.CmsgSpace(maxFiles*4))
		n, cn, _, _, err := c.ReadMsgUnix(chunk, control)
		if err != nil {
			return message{}, err
		}
		if n == 0 {
			return message{}, io.EOF
		}
		c.buffer = append(c.buffer, chunk[:n]...)
		controls, _ := unix.ParseSocketControlMessage(control[:cn])
		for i := range controls {
			fds, _ := unix.ParseUnixRights(&controls[i])
			c.fds = append(c.fds, fds...)
		}
	}
}

func (c *conn) nextFrame() (m message, ok bool, err error) {
	for len(c.buffer) >= headerSize {
		kind := c.buffer[0]
		size := int(binary.NativeEndian.Uint32(c.buffer[4:]))
		files := int(binary.NativeEndian.Uint32(c.buffer[8:]))
		if kind == frameFiles { // a later frame claims these
			c.buffer = c.buffer[headerSize:]
			continue
		}
		end := headerSize
		if kind == frameInline {
			end += size
		}
		if len(c.buffer) < end {
			return m, false, nil
		}
		if files > len(c.fds) || kind > frameShared {
			return m, false, fmt.Errorf("bad frame: type %d, %d files", kind, files)
		}
		m.fds = append([]int(nil), c.fds[:files]...)
		m.data = append([]byte(nil), c.buffer[headerSize:end]...)
		c.fds, c.buffer = c.fds[files:], c.buffer[end:]
		if kind == frameShared {
			if files == 0 {
				return m, false, errors.New("shared payload without its file")
			}
			fd := m.fds[files-1]
			m.fds, m.data = m.fds[:files-1], make([]byte, size)
			_, err = unix.Pread(fd, m.data, 0)
			unix.Close(fd)
		}
		return m, err == nil, err
	}
	return m, false, nil
}

func memfd(data []byte) (int, error) {
	fd, err := unix.MemfdCreate("gobird", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return -1, err
	}
	if _, err := unix.Write(fd, data); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func closeAll(fds []int) {
	for _, fd := range fds {
		unix.Close(fd)
	}
}
