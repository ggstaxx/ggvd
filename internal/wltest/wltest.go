//go:build linux

// Package wltest shows the pictures of ggvdtest on an output of a
// Wayland compositor, for a test of capture to capture. It draws them on
// a layer surface that covers the output and takes no input, so a test
// neither steals the focus nor needs a window placed.
package wltest

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/internal/wl"
)

// Screen is the pictures of ggvdtest shown on an output.
type Screen struct {
	c             *wl.Conn
	surface       uint32
	buffers       [2]shm
	next          int
	Width, Height int

	mu     sync.Mutex
	n      int
	stop   chan struct{}
	done   chan struct{}
	closed bool
}

type shm struct {
	id    uint32
	frame *ggvd.Frame
}

// Show covers the output named with picture 0, a pixel of the picture to
// a pixel of the output. The compositor must have wlr-layer-shell and
// wp-viewporter.
func Show(output string) (*Screen, error) {
	c, err := wl.Connect()
	if err != nil {
		return nil, err
	}
	s := &Screen{c: c}
	if err := s.start(output); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (s *Screen) start(name string) error {
	c := s.c
	need := map[string]uint32{"wl_compositor": 4, "wl_shm": 1, "zwlr_layer_shell_v1": 1, "wp_viewporter": 1}
	bound := map[string]uint32{}
	for iface, version := range need {
		g, ok := c.Find(iface)
		if !ok {
			return fmt.Errorf("wltest: the compositor has no %s", iface)
		}
		id, err := c.Bind(g, version)
		if err != nil {
			return err
		}
		bound[iface] = id
	}
	// The output, by its name.
	var output uint32
	names := map[uint32]string{}
	type size struct{ w, h int }
	modes := map[uint32]size{}
	for _, g := range c.Globals {
		if g.Interface != "wl_output" {
			continue
		}
		id, err := c.Bind(g, 4)
		if err != nil {
			return err
		}
		c.Handle(id, func(opcode uint16, m *wl.Message) {
			switch opcode {
			case 1:
				if flags := m.Uint(); flags&1 != 0 {
					modes[id] = size{int(m.Int()), int(m.Int())}
				}
			case 4:
				names[id] = m.String()
			}
		})
	}
	if err := c.Roundtrip(); err != nil {
		return err
	}
	for id, n := range names {
		if n == name {
			output = id
		}
	}
	if output == 0 {
		return fmt.Errorf("wltest: no output %q", name)
	}

	s.surface = c.NewID()
	layer := c.NewID()
	var serial uint32
	var width, height uint32
	configured := false
	c.Handle(layer, func(opcode uint16, m *wl.Message) {
		if opcode == 0 {
			serial, width, height = m.Uint(), m.Uint(), m.Uint()
			configured = true
		}
	})
	err := errors.Join(
		c.Send(bound["wl_compositor"], 0, s.surface),
		// The overlay layer, anchored to the four edges.
		c.Send(bound["zwlr_layer_shell_v1"], 0, layer, s.surface, output, uint32(3), "ggvd-test"),
		c.Send(layer, 0, uint32(0), uint32(0)),
		c.Send(layer, 1, uint32(15)),
		c.Send(layer, 2, int32(-1)),
		c.Send(layer, 4, uint32(0)),
		c.Send(s.surface, 6),
	)
	if err != nil {
		return err
	}
	for !configured {
		if err := c.Dispatch(); err != nil {
			return err
		}
	}
	// The buffers are of the pixels of the output, and a viewport lays
	// them over the surface, whatever the scale of the output: a pixel
	// drawn is a pixel shown.
	s.Width, s.Height = modes[output].w, modes[output].h
	if s.Width <= 0 || s.Height <= 0 || width == 0 || height == 0 {
		return fmt.Errorf("wltest: an output of %dx%d gives the surface %dx%d", s.Width, s.Height, width, height)
	}
	viewport := c.NewID()
	err = errors.Join(
		c.Send(layer, 6, serial),
		c.Send(bound["wp_viewporter"], 1, viewport, s.surface),
		c.Send(viewport, 2, int32(width), int32(height)),
	)
	if err != nil {
		return err
	}
	for i := range s.buffers {
		if err := s.newBuffer(bound["wl_shm"], &s.buffers[i]); err != nil {
			return err
		}
	}
	return s.Draw(0)
}

func (s *Screen) newBuffer(shmID uint32, b *shm) error {
	stride, size := 4*s.Width, 4*s.Width*s.Height
	fd, err := unix.MemfdCreate("ggvd-test", unix.MFD_CLOEXEC)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		return err
	}
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return err
	}
	b.frame = &ggvd.Frame{Format: ggvd.FormatBGRX, Width: s.Width, Height: s.Height}
	b.frame.Planes[0] = ggvd.Plane{Data: data, Stride: stride}
	pool := s.c.NewID()
	b.id = s.c.NewID()
	return errors.Join(
		s.c.Send(shmID, 0, pool, wl.FD(fd), int32(size)),
		s.c.Send(pool, 0, b.id, int32(0), int32(s.Width), int32(s.Height), int32(stride), uint32(1)),
	)
}

// Draw shows picture n, and returns once the compositor has it.
func (s *Screen) Draw(n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draw(n)
}

func (s *Screen) draw(n int) error {
	b := &s.buffers[s.next]
	s.next = 1 - s.next
	ggvdtest.Draw(b.frame, n)
	s.n = n
	err := errors.Join(
		s.c.Send(s.surface, 1, b.id, int32(0), int32(0)),
		s.c.Send(s.surface, 9, int32(0), int32(0), int32(s.Width), int32(s.Height)),
		s.c.Send(s.surface, 6),
	)
	if err != nil {
		return err
	}
	return s.c.Roundtrip()
}

// Animate shows the pictures one after another, frameRate a second,
// from the one after the last shown, until Close.
func (s *Screen) Animate(frameRate int) {
	s.stop, s.done = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(s.done)
		tick := time.NewTicker(time.Second / time.Duration(frameRate))
		defer tick.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
			}
			s.mu.Lock()
			err := s.draw(s.n + 1)
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
}

// Close takes the pictures off the output.
func (s *Screen) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.stop != nil {
		close(s.stop)
		<-s.done
	}
	return s.c.Close()
}
