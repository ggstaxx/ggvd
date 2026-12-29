//go:build linux

// Package wl is a small Wayland client on the wire: a socket, objects
// with numbers, requests written and events read. It has what screen
// capture needs and no more.
package wl

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// FD is a file descriptor to send with a request.
type FD int

// Handler is given the events of an object.
type Handler func(opcode uint16, m *Message)

// Global is something the compositor offers, as the registry lists it.
type Global struct {
	Name      uint32
	Interface string
	Version   uint32
}

// Conn is a connection to a compositor. It is used from one goroutine
// at a time, but for SetReadDeadline and Close.
type Conn struct {
	c        *net.UnixConn
	handlers map[uint32]Handler
	next     uint32
	free     []uint32
	in       []byte
	registry uint32
	// Globals are the globals the compositor has announced.
	Globals []Global
	// err is what ended the connection: a protocol error, most often.
	err error
}

// Connect connects to the compositor the environment names, and reads
// its globals.
func Connect() (*Conn, error) {
	name := os.Getenv("WAYLAND_DISPLAY")
	if name == "" {
		name = "wayland-0"
	}
	if !filepath.IsAbs(name) {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			return nil, errors.New("wayland: XDG_RUNTIME_DIR is not set")
		}
		name = filepath.Join(dir, name)
	}
	uc, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("wayland: %w", err)
	}
	c := &Conn{c: uc, handlers: map[uint32]Handler{}, next: 2}
	// The display is object 1: it reports errors, and the numbers of
	// objects that are free to use again.
	c.handlers[1] = func(opcode uint16, m *Message) {
		switch opcode {
		case 0:
			object, code, text := m.Uint(), m.Uint(), m.String()
			c.err = fmt.Errorf("wayland: protocol error %d on object %d: %s", code, object, text)
		case 1:
			id := m.Uint()
			delete(c.handlers, id)
			c.free = append(c.free, id)
		}
	}
	c.registry = c.NewID()
	c.Handle(c.registry, func(opcode uint16, m *Message) {
		switch opcode {
		case 0:
			c.Globals = append(c.Globals, Global{Name: m.Uint(), Interface: m.String(), Version: m.Uint()})
		case 1:
			name := m.Uint()
			for i, g := range c.Globals {
				if g.Name == name {
					c.Globals = append(c.Globals[:i], c.Globals[i+1:]...)
					break
				}
			}
		}
	})
	if err := c.Send(1, 1, c.registry); err != nil {
		c.Close()
		return nil, err
	}
	if err := c.Roundtrip(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Close closes the connection. The compositor frees everything the
// client had.
func (c *Conn) Close() error { return c.c.Close() }

// SetReadDeadline makes Dispatch return with an error at the time, or
// never for the zero time. It may be called while Dispatch waits.
func (c *Conn) SetReadDeadline(t time.Time) { c.c.SetReadDeadline(t) }

// NewID is a number for a new object.
func (c *Conn) NewID() uint32 {
	if n := len(c.free); n > 0 {
		id := c.free[n-1]
		c.free = c.free[:n-1]
		return id
	}
	id := c.next
	c.next++
	return id
}

// Handle gives the events of an object to h. Events of an object without
// a handler are dropped.
func (c *Conn) Handle(id uint32, h Handler) { c.handlers[id] = h }

// Find is the global of an interface, if the compositor has it.
func (c *Conn) Find(iface string) (Global, bool) {
	for _, g := range c.Globals {
		if g.Interface == iface {
			return g, true
		}
	}
	return Global{}, false
}

// Bind makes an object for a global, at the version given or the
// compositor's if that is lower, and returns its number.
func (c *Conn) Bind(g Global, version uint32) (uint32, error) {
	id := c.NewID()
	return id, c.Send(c.registry, 0, g.Name, g.Interface, min(version, g.Version), id)
}

// Send writes a request of an object. The arguments are uint32, int32,
// string, []byte (an array) and FD values, in the order of the protocol.
func (c *Conn) Send(id uint32, opcode uint16, args ...any) error {
	if c.err != nil {
		return c.err
	}
	msg := make([]byte, 8, 64)
	var fds []int
	for _, arg := range args {
		switch v := arg.(type) {
		case uint32:
			msg = binary.NativeEndian.AppendUint32(msg, v)
		case int32:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(v))
		case string:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(len(v)+1))
			msg = append(msg, v...)
			msg = append(msg, 0)
			msg = pad(msg)
		case []byte:
			msg = binary.NativeEndian.AppendUint32(msg, uint32(len(v)))
			msg = append(msg, v...)
			msg = pad(msg)
		case FD:
			fds = append(fds, int(v))
		default:
			panic(fmt.Sprintf("wl: argument of type %T", arg))
		}
	}
	binary.NativeEndian.PutUint32(msg, id)
	binary.NativeEndian.PutUint32(msg[4:], uint32(len(msg))<<16|uint32(opcode))
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := c.c.WriteMsgUnix(msg, oob, nil); err != nil {
		return fmt.Errorf("wayland: %w", err)
	}
	return nil
}

func pad(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// Dispatch waits for events, and gives each that has come to the handler
// of its object. It returns after one read, with what the handlers left
// in the connection: a protocol error ends it for good.
func (c *Conn) Dispatch() error {
	if c.err != nil {
		return c.err
	}
	buf := make([]byte, 4096)
	oob := make([]byte, 256)
	n, oobn, _, _, err := c.c.ReadMsgUnix(buf, oob)
	n, oobn = max(n, 0), max(oobn, 0)
	if oobn > 0 {
		// No event that is listened to here carries a file descriptor.
		if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
			for _, m := range msgs {
				if fds, err := syscall.ParseUnixRights(&m); err == nil {
					for _, fd := range fds {
						syscall.Close(fd)
					}
				}
			}
		}
	}
	c.in = append(c.in, buf[:n]...)
	for len(c.in) >= 8 {
		id := binary.NativeEndian.Uint32(c.in)
		word := binary.NativeEndian.Uint32(c.in[4:])
		size, opcode := int(word>>16), uint16(word)
		if size < 8 {
			c.err = errors.New("wayland: a message shorter than its header")
			return c.err
		}
		if len(c.in) < size {
			break
		}
		body := c.in[8:size]
		c.in = c.in[size:]
		if h := c.handlers[id]; h != nil {
			h(opcode, &Message{b: body})
		}
		if c.err != nil {
			return c.err
		}
	}
	if err != nil {
		if n == 0 && errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
		if n == 0 {
			return fmt.Errorf("wayland: %w", err)
		}
	} else if n == 0 {
		c.err = errors.New("wayland: the compositor closed the connection")
		return c.err
	}
	return nil
}

// Roundtrip waits until the compositor has handled every request sent so
// far, and its events for them have been given to their handlers.
func (c *Conn) Roundtrip() error {
	done := false
	id := c.NewID()
	c.Handle(id, func(uint16, *Message) { done = true })
	if err := c.Send(1, 0, id); err != nil {
		return err
	}
	for !done {
		if err := c.Dispatch(); err != nil {
			return err
		}
	}
	return nil
}

// Message is the arguments of an event, read in order.
type Message struct{ b []byte }

// Uint reads an unsigned integer, or a new object's number.
func (m *Message) Uint() uint32 {
	if len(m.b) < 4 {
		m.b = nil
		return 0
	}
	v := binary.NativeEndian.Uint32(m.b)
	m.b = m.b[4:]
	return v
}

// Int reads a signed integer.
func (m *Message) Int() int32 { return int32(m.Uint()) }

// Array reads an array.
func (m *Message) Array() []byte {
	n := int(m.Uint())
	padded := (n + 3) &^ 3
	if n < 0 || padded > len(m.b) {
		m.b = nil
		return nil
	}
	v := m.b[:n]
	m.b = m.b[padded:]
	return v
}

// String reads a string.
func (m *Message) String() string {
	v := m.Array()
	if len(v) > 0 && v[len(v)-1] == 0 {
		v = v[:len(v)-1]
	}
	return string(v)
}
