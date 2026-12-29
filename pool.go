package ggvd

import "sync"

// Pool lends frames in CPU memory and takes them back when they are
// released, so that a stream of frames of one size allocates a few times
// and no more. The zero Pool is ready, and may be used from several
// goroutines.
type Pool struct {
	mu   sync.Mutex
	free []*Frame
}

// Get lends a frame of the format and size. Its pixels are whatever an
// earlier frame left there. Release gives it back to the pool.
func (p *Pool) Get(format PixelFormat, width, height int) *Frame {
	p.mu.Lock()
	for len(p.free) > 0 {
		f := p.free[len(p.free)-1]
		p.free = p.free[:len(p.free)-1]
		// A frame of another size is of a stream that ended.
		if f.Format == format && f.Width == width && f.Height == height {
			p.mu.Unlock()
			f.PTS, f.Color = 0, Color{}
			return f.OnRelease(p.put)
		}
	}
	p.mu.Unlock()
	return NewFrame(format, width, height).OnRelease(p.put)
}

func (p *Pool) put(f *Frame) {
	p.mu.Lock()
	p.free = append(p.free, f)
	p.mu.Unlock()
}
