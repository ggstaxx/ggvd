//go:build linux

// Package wlcapture captures an output or a window of a Wayland
// compositor with the ext-image-copy-capture-v1 protocol, spoken in Go on
// the compositor's socket: no library, and no dialog.
//
// Compositors built on wlroots 0.19 or later have the protocol, as do
// Hyprland, niri and COSMIC. GNOME and KDE do not, and neither does a
// sandbox: there, and wherever the user is to choose what is shared in
// the system's own dialog, the portal is the way. Open returns an error
// that wraps ggvd.ErrUnavailable where the protocol is missing.
package wlcapture

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
	"github.com/ggstaxx/ggvd/internal/wl"
)

// Output is a screen of the compositor.
type Output struct {
	// Name is the name the compositor gives the output, such as "DP-1".
	Name        string
	Description string
	// Width and Height are the size of its mode, in pixels.
	Width, Height int

	id uint32
}

// Window is a window of the compositor.
type Window struct {
	// ID names the window for as long as it lives.
	ID    string
	Title string
	// AppID is the name of the application the window is of.
	AppID string

	id uint32
}

// Options say what to capture.
type Options struct {
	// Output is the name of the output to capture. Empty takes the
	// first, unless Window is set.
	Output string
	// Window is the ID of the window to capture, from Windows. Capturing
	// a window has no test: it was run by hand, once, on Hyprland.
	Window string
	// Cursor has the pointer drawn into the frames.
	Cursor bool
	// DMABuf has the frames in GPU memory as well, as DMA-BUFs, which an
	// encoder on the same GPU takes without a copy. They can still be
	// read in CPU memory. It needs libgbm and a compositor that takes
	// linear buffers: without them the frames are as without it.
	DMABuf bool
}

const (
	manager        = "ext_image_copy_capture_manager_v1"
	outputSources  = "ext_output_image_capture_source_manager_v1"
	windowSources  = "ext_foreign_toplevel_image_capture_source_manager_v1"
	toplevelList   = "ext_foreign_toplevel_list_v1"
	maxBuffers     = 4
	formatARGB8888 = 0
	formatXRGB8888 = 1
	formatXBGR8888 = 0x34324258
	formatABGR8888 = 0x34324241
)

// connect connects to the compositor and checks that it captures.
func connect() (*wl.Conn, error) {
	c, err := wl.Connect()
	if err != nil {
		return nil, fmt.Errorf("wlcapture: %w: %w", ggvd.ErrUnavailable, err)
	}
	for _, name := range []string{manager, outputSources, "wl_shm"} {
		if _, ok := c.Find(name); !ok {
			c.Close()
			return nil, fmt.Errorf("wlcapture: %w: the compositor has no %s", ggvd.ErrUnavailable, name)
		}
	}
	return c, nil
}

// outputs binds every output and reads what it is.
func outputs(c *wl.Conn) ([]Output, error) {
	var list []*Output
	for _, g := range c.Globals {
		if g.Interface != "wl_output" {
			continue
		}
		id, err := c.Bind(g, 4)
		if err != nil {
			return nil, err
		}
		o := &Output{id: id}
		list = append(list, o)
		c.Handle(id, func(opcode uint16, m *wl.Message) {
			switch opcode {
			case 1: // mode
				if flags := m.Uint(); flags&1 != 0 {
					o.Width, o.Height = int(m.Int()), int(m.Int())
				}
			case 4:
				o.Name = m.String()
			case 5:
				o.Description = m.String()
			}
		})
	}
	if err := c.Roundtrip(); err != nil {
		return nil, err
	}
	out := make([]Output, len(list))
	for i, o := range list {
		out[i] = *o
	}
	return out, nil
}

// windows reads the list of windows.
func windows(c *wl.Conn) ([]Window, error) {
	g, ok := c.Find(toplevelList)
	if !ok {
		return nil, fmt.Errorf("wlcapture: %w: the compositor has no %s", ggvd.ErrUnavailable, toplevelList)
	}
	var list []*Window
	id, err := c.Bind(g, 1)
	if err != nil {
		return nil, err
	}
	c.Handle(id, func(opcode uint16, m *wl.Message) {
		if opcode != 0 {
			return
		}
		w := &Window{id: m.Uint()}
		list = append(list, w)
		c.Handle(w.id, func(opcode uint16, m *wl.Message) {
			switch opcode {
			case 0: // closed
				w.id = 0
			case 2:
				w.Title = m.String()
			case 3:
				w.AppID = m.String()
			case 4:
				w.ID = m.String()
			}
		})
	})
	// One round trip for the windows, and one for what they are.
	for range 2 {
		if err := c.Roundtrip(); err != nil {
			return nil, err
		}
	}
	var out []Window
	for _, w := range list {
		if w.id != 0 {
			out = append(out, *w)
		}
	}
	return out, nil
}

// Outputs lists the outputs of the compositor.
func Outputs() ([]Output, error) {
	c, err := connect()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return outputs(c)
}

// Windows lists the windows of the compositor.
func Windows() ([]Window, error) {
	c, err := connect()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return windows(c)
}

// buffer is shared memory the compositor copies a frame into.
type buffer struct {
	id, pool      uint32
	data          []byte
	width, height int
	format        ggvd.PixelFormat
	// lent says that a frame of the buffer is with the caller.
	lent bool
	// stale says that the buffer is of a size the source has left, and
	// goes when it comes back.
	stale bool
	frame ggvd.Frame

	// A buffer in GPU memory has these: the buffer object of libgbm, its
	// DMA-BUF, and where its rows are in data.
	bo             uintptr
	fd             int
	stride, offset int
	dma            *ggvd.DMABuf
}

// Source is a capture session. It implements ggvd.Source. Its frames are
// ggvd.FormatBGRX or another format of red, green and blue, in CPU
// memory, in the pixels of the output: a rotated output gives frames that
// are not turned upright.
type Source struct {
	// mu is held by ReadFrame for as long as it runs, and by Close
	// after it has closed the connection.
	mu      sync.Mutex
	c       *wl.Conn
	shm     uint32
	session uint32
	closed  atomic.Bool

	// What the compositor asks of a buffer.
	width, height int
	shmFormat     uint32
	format        ggvd.PixelFormat
	// shmPixels is the format of buffers in shared memory, and format
	// that of the buffers that are made now.
	shmPixels ggvd.PixelFormat

	// Buffers are in GPU memory while useDMA is set: of dmaFourCC, made
	// by alloc and handed over through dmabuf.
	wantDMA   bool
	useDMA    bool
	dmaFourCC uint32
	dmabuf    uint32
	alloc     *allocator
	// changed says that it asked for something new.
	changed bool
	stopped bool

	// bufMu guards the flags of the buffers, which Release changes from
	// any goroutine, and released is signalled when one comes back.
	bufMu    sync.Mutex
	buffers  []*buffer
	released chan struct{}

	first    time.Duration
	hasFirst bool
}

var _ ggvd.Source = (*Source)(nil)

// Open starts capturing.
func Open(o Options) (*Source, error) {
	c, err := connect()
	if err != nil {
		return nil, err
	}
	s := &Source{c: c, released: make(chan struct{}, 1), wantDMA: o.DMABuf}
	if err := s.start(o); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (s *Source) start(o Options) error {
	c := s.c
	source := c.NewID()
	if o.Window != "" {
		g, ok := c.Find(windowSources)
		if !ok {
			return fmt.Errorf("wlcapture: %w: the compositor has no %s", ggvd.ErrUnavailable, windowSources)
		}
		list, err := windows(c)
		if err != nil {
			return err
		}
		var window *Window
		for i := range list {
			if list[i].ID == o.Window {
				window = &list[i]
			}
		}
		if window == nil {
			return fmt.Errorf("wlcapture: no window %q", o.Window)
		}
		sources, err := c.Bind(g, 1)
		if err != nil {
			return err
		}
		if err := c.Send(sources, 0, source, window.id); err != nil {
			return err
		}
	} else {
		list, err := outputs(c)
		if err != nil {
			return err
		}
		var output *Output
		for i := range list {
			if o.Output == "" || list[i].Name == o.Output {
				output = &list[i]
				break
			}
		}
		if output == nil {
			return fmt.Errorf("wlcapture: no output %q", o.Output)
		}
		g, _ := c.Find(outputSources)
		sources, err := c.Bind(g, 1)
		if err != nil {
			return err
		}
		if err := c.Send(sources, 0, source, output.id); err != nil {
			return err
		}
	}

	g, _ := c.Find("wl_shm")
	var err error
	if s.shm, err = c.Bind(g, 1); err != nil {
		return err
	}
	g, _ = c.Find(manager)
	mgr, err := c.Bind(g, 1)
	if err != nil {
		return err
	}
	options := uint32(0)
	if o.Cursor {
		options = 1
	}
	s.session = c.NewID()
	// What the compositor asks of a buffer comes in a batch that ends
	// with done, and comes again when the source changes size.
	var width, height int
	var formats []uint32
	// The device that buffers in GPU memory are to be of, and the
	// formats it takes linear.
	var device uint64
	var linear []uint32
	c.Handle(s.session, func(opcode uint16, m *wl.Message) {
		switch opcode {
		case 0:
			width, height = int(m.Uint()), int(m.Uint())
		case 1:
			formats = append(formats, m.Uint())
		case 2:
			if dev := m.Array(); len(dev) == 8 {
				device = binary.NativeEndian.Uint64(dev)
			}
		case 3:
			format, modifiers := m.Uint(), m.Array()
			for i := 0; i+8 <= len(modifiers); i += 8 {
				if binary.NativeEndian.Uint64(modifiers[i:]) == modifierLinear {
					linear = append(linear, format)
				}
			}
		case 4:
			s.width, s.height = width, height
			s.shmFormat, s.shmPixels = pick(formats)
			s.format = s.shmPixels
			s.useDMA = false
			if s.wantDMA {
				s.pickDMA(device, linear)
			}
			s.changed = true
			formats, linear = nil, nil
		case 5:
			s.stopped = true
		}
	})
	if err := c.Send(mgr, 0, s.session, source, options); err != nil {
		return err
	}
	if err := c.Roundtrip(); err != nil {
		return err
	}
	for !s.changed && !s.stopped {
		if err := c.Dispatch(); err != nil {
			return err
		}
	}
	if s.stopped {
		return errors.New("wlcapture: the compositor stopped the capture as it began")
	}
	if s.format == ggvd.FormatUnknown {
		return fmt.Errorf("wlcapture: %w: the compositor offers no format of 8 bits a channel in shared memory", ggvd.ErrUnavailable)
	}
	return nil
}

// pick chooses a format of those the compositor takes.
func pick(formats []uint32) (uint32, ggvd.PixelFormat) {
	for _, want := range []struct {
		shm    uint32
		format ggvd.PixelFormat
	}{
		{formatXRGB8888, ggvd.FormatBGRX},
		{formatARGB8888, ggvd.FormatBGRA},
		{formatXBGR8888, ggvd.FormatRGBX},
		{formatABGR8888, ggvd.FormatRGBA},
	} {
		for _, f := range formats {
			if f == want.shm {
				return want.shm, want.format
			}
		}
	}
	return 0, ggvd.FormatUnknown
}

// newBuffer makes a buffer of the size and format asked for.
func (s *Source) newBuffer() (*buffer, error) {
	stride := 4 * s.width
	size := stride * s.height
	fd, err := unix.MemfdCreate("ggvd-capture", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("wlcapture: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		return nil, fmt.Errorf("wlcapture: %w", err)
	}
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("wlcapture: %w", err)
	}
	b := &buffer{pool: s.c.NewID(), data: data, width: s.width, height: s.height, format: s.format}
	b.id = s.c.NewID()
	err = errors.Join(
		s.c.Send(s.shm, 0, b.pool, wl.FD(fd), int32(size)),
		s.c.Send(b.pool, 0, b.id, int32(0), int32(s.width), int32(s.height), int32(stride), s.shmFormat),
	)
	if err != nil {
		unix.Munmap(data)
		return nil, err
	}
	return b, nil
}

// drop frees a buffer, with the compositor if the connection stands.
func (s *Source) drop(b *buffer) {
	if !s.closed.Load() {
		s.c.Send(b.id, 0)
		if b.pool != 0 {
			s.c.Send(b.pool, 1)
		}
	}
	s.unmap(b)
}

// unmap lets go of the memory of a buffer.
func (s *Source) unmap(b *buffer) {
	if b.data != nil {
		unix.Munmap(b.data)
		b.data = nil
	}
	if b.dma != nil {
		unix.Close(b.fd)
		dl.Call(s.alloc.g.boDestroy, b.bo)
		b.dma = nil
	}
}

// pickDMA has the buffers made in GPU memory, if the compositor takes a
// linear format that is known here and the device can be opened.
func (s *Source) pickDMA(device uint64, linear []uint32) {
	g, ok := s.c.Find(linuxDmabuf)
	if !ok || g.Version < 2 {
		return
	}
	for _, want := range drmFormats {
		if !slices.Contains(linear, want.fourcc) {
			continue
		}
		if s.alloc == nil {
			alloc, err := newAllocator(device)
			if err != nil {
				return
			}
			id, err := s.c.Bind(g, 3)
			if err != nil {
				alloc.close()
				return
			}
			s.alloc, s.dmabuf = alloc, id
		}
		s.useDMA, s.dmaFourCC, s.format = true, want.fourcc, want.format
		return
	}
}

// free finds a buffer to capture into, making one if all are lent and
// there may be more, and frees those of a size left behind.
func (s *Source) free() (*buffer, error) {
	s.bufMu.Lock()
	var found *buffer
	kept := s.buffers[:0]
	var stale []*buffer
	for _, b := range s.buffers {
		switch {
		case b.stale && !b.lent:
			stale = append(stale, b)
			continue
		case !b.stale && !b.lent && found == nil:
			found = b
		}
		kept = append(kept, b)
	}
	s.buffers = kept
	n := len(kept)
	s.bufMu.Unlock()
	for _, b := range stale {
		s.drop(b)
	}
	if found != nil || n >= maxBuffers {
		return found, nil
	}
	var b *buffer
	var err error
	if s.useDMA {
		// A device that makes no buffer leaves shared memory.
		if b, err = s.newDMABuffer(); err != nil {
			s.useDMA, s.format = false, s.shmPixels
		}
	}
	if !s.useDMA {
		if b, err = s.newBuffer(); err != nil {
			return nil, err
		}
	}
	s.bufMu.Lock()
	s.buffers = append(s.buffers, b)
	s.bufMu.Unlock()
	return b, nil
}

// ReadFrame waits until the output or window changes, and lends a frame
// of it. The first frame comes at once.
func (s *Source) ReadFrame(ctx context.Context) (*ggvd.Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The wait for an event ends when the context does.
	stop := context.AfterFunc(ctx, func() { s.c.SetReadDeadline(time.Now()) })
	defer func() {
		if !stop() {
			s.c.SetReadDeadline(time.Time{})
		}
	}()
	for failures := 0; ; {
		if s.closed.Load() {
			return nil, ggvd.ErrClosed
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.stopped {
			return nil, errors.New("wlcapture: the capture ended: its output or window is gone")
		}
		if s.changed {
			s.changed = false
			s.bufMu.Lock()
			for _, b := range s.buffers {
				b.stale = true
			}
			s.bufMu.Unlock()
		}
		b, err := s.free()
		if err != nil {
			return nil, s.fail(ctx, err)
		}
		if b == nil {
			// Every buffer is lent: wait for one to come back.
			select {
			case <-s.released:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}

		const (
			waiting = iota
			ready
			failed
		)
		state, reason := waiting, uint32(0)
		var pts time.Duration
		frame := s.c.NewID()
		s.c.Handle(frame, func(opcode uint16, m *wl.Message) {
			switch opcode {
			case 2:
				hi, lo, nsec := m.Uint(), m.Uint(), m.Uint()
				pts = time.Duration(uint64(hi)<<32|uint64(lo))*time.Second + time.Duration(nsec)
			case 3:
				state = ready
			case 4:
				state, reason = failed, m.Uint()
			}
		})
		err = errors.Join(
			s.c.Send(s.session, 0, frame),
			s.c.Send(frame, 1, b.id),
			s.c.Send(frame, 2, int32(0), int32(0), int32(b.width), int32(b.height)),
			s.c.Send(frame, 3),
		)
		for err == nil && state == waiting {
			err = s.c.Dispatch()
		}
		// The frame object goes, whatever became of it.
		if !s.closed.Load() {
			s.c.Send(frame, 0)
		}
		if err != nil {
			return nil, s.fail(ctx, err)
		}
		if state == failed {
			// A failure for the size of the buffer follows new sizes,
			// which the next round takes up. One for no reason given is
			// tried again a few times.
			if reason == 2 {
				s.stopped = true
			} else if reason != 1 {
				if failures++; failures > 3 {
					return nil, errors.New("wlcapture: the compositor fails to capture")
				}
			}
			continue
		}

		if !s.hasFirst {
			s.first, s.hasFirst = pts, true
		}
		s.bufMu.Lock()
		b.lent = true
		s.bufMu.Unlock()
		b.frame = ggvd.Frame{Format: b.format, Width: b.width, Height: b.height, PTS: pts - s.first, DMABuf: b.dma}
		b.frame.Planes[0] = ggvd.Plane{Data: b.data, Stride: 4 * b.width}
		if b.dma != nil {
			b.frame.Planes[0] = ggvd.Plane{Data: b.data[b.offset:], Stride: b.stride}
			b.sync(dmabufSyncStart)
		}
		return b.frame.OnRelease(func(*ggvd.Frame) {
			b.sync(dmabufSyncEnd)
			s.bufMu.Lock()
			b.lent = false
			s.bufMu.Unlock()
			select {
			case s.released <- struct{}{}:
			default:
			}
		}), nil
	}
}

// fail is the error to return for err: that of the context or of Close,
// if one of them is what cut the wait short.
func (s *Source) fail(ctx context.Context, err error) error {
	if s.closed.Load() {
		return ggvd.ErrClosed
	}
	if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Close ends the capture. Frames still lent are to be released first:
// their memory goes with the source.
func (s *Source) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	s.c.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	for _, b := range s.buffers {
		s.unmap(b)
	}
	s.buffers = nil
	if s.alloc != nil {
		s.alloc.close()
		s.alloc = nil
	}
	return nil
}
