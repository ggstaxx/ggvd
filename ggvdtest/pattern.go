// Package ggvdtest has what tests of video need and no machine is sure to
// have: pictures that move, a source of them, and a measure of how close
// one picture is to another.
package ggvdtest

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/ggstaxx/ggvd"
)

// Draw draws picture n of a made-up screen into the frame, which is in a
// format of red, green and blue in CPU memory: a still desktop, a window
// of lines of text that scrolls, a block that crosses it, and n itself in
// binary along the top, for a test to read back.
func Draw(f *ggvd.Frame, n int) {
	if !f.Format.IsRGB() {
		panic("ggvdtest: Draw into " + f.Format.String())
	}
	ri, bi := 2, 0
	if f.Format == ggvd.FormatRGBA || f.Format == ggvd.FormatRGBX {
		ri, bi = 0, 2
	}
	w, h := f.Width, f.Height
	p := f.Planes[0]
	set := func(row []byte, x int, r, g, b uint8) {
		row[4*x+ri], row[4*x+1], row[4*x+bi], row[4*x+3] = r, g, b, 0xff
	}
	// The window of text, and the block.
	wx0, wy0, wx1, wy1 := w/8, h/6, w*7/8, h*5/6
	side := max(h/8, 4)
	bx := (n * max(w/120, 1)) % max(w-side, 1)
	by := h/2 - side/2 + int(float64(h)/4*math.Sin(float64(n)/20))
	for y := range h {
		row := p.Data[y*p.Stride:][:4*w]
		for x := range w {
			switch {
			case y < 16 && x < 16*24:
				// The number of the picture, a bit to each square.
				v := uint8(0)
				if n>>(x/16)&1 == 1 {
					v = 255
				}
				set(row, x, v, v, v)
			case x >= bx && x < bx+side && y >= by && y < by+side:
				set(row, x, 230, 60, 40)
			case x >= wx0 && x < wx1 && y >= wy0 && y < wy1:
				// Lines of text, 12 pixels apart, that move up 3 pixels a
				// picture.
				line := (y - wy0 + 3*n) / 12
				in := (y - wy0 + 3*n) % 12
				hash := uint32(line*2654435761) ^ uint32(x/7*40503)
				hash ^= hash >> 13
				hash *= 0x5bd1e995
				ink := in >= 2 && in < 9 && x-wx0 > 8 && x-wx0 < int(hash>>8%uint32(max(wx1-wx0, 1))) && hash>>3&7 > 1 && (x+in)%3 != 0
				if ink {
					set(row, x, 20, 20, 30)
				} else {
					set(row, x, 250, 250, 245)
				}
			default:
				// The desktop: a slope of colour that stays as it is.
				set(row, x, uint8(40+x*120/w), uint8(60+y*100/h), uint8(140-x*60/w))
			}
		}
	}
}

// Number reads back the n that Draw wrote along the top of a picture of
// red, green and blue.
func Number(f *ggvd.Frame) int {
	p := f.Planes[0]
	row := p.Data[8*p.Stride:]
	n := 0
	for bit := range 24 {
		if 4*(16*bit+8)+1 < len(row) && row[4*(16*bit+8)+1] > 127 {
			n |= 1 << bit
		}
	}
	return n
}

// PSNR is how close the pictures a and b are, in decibels, over all the
// samples of their planes: about 30 is poor, 40 is good, and identical
// pictures give infinity. They are of one size and one format, in CPU
// memory.
func PSNR(a, b *ggvd.Frame) float64 {
	if a.Format != b.Format || a.Width != b.Width || a.Height != b.Height {
		panic("ggvdtest: PSNR of pictures that differ in kind")
	}
	var sum, count float64
	for i := range a.Format.Planes() {
		pa, pb := a.Planes[i], b.Planes[i]
		rows := planeRows(a, i)
		width := len(pa.Data) - pa.Stride*(rows-1)
		for y := range rows {
			ra, rb := pa.Data[y*pa.Stride:][:width], pb.Data[y*pb.Stride:][:width]
			var s uint64
			for x := range ra {
				d := int(ra[x]) - int(rb[x])
				s += uint64(d * d)
			}
			sum += float64(s)
			count += float64(width)
		}
	}
	if sum == 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(255*255*count/sum)
}

func planeRows(f *ggvd.Frame, plane int) int {
	if plane == 0 || f.Format.IsRGB() {
		return f.Height
	}
	return (f.Height + 1) / 2
}

// Source is a ggvd.Source of the pictures of Draw, at a steady rate.
type Source struct {
	format        ggvd.PixelFormat
	width, height int
	interval      time.Duration
	pool          ggvd.Pool

	mu     sync.Mutex
	n      int
	start  time.Time
	closed chan struct{}
	once   sync.Once
}

var _ ggvd.Source = (*Source)(nil)

// NewSource makes a source of pictures of the size, in ggvd.FormatBGRX
// as screens are, at frameRate pictures a second. A frameRate of zero
// gives each picture as soon as it is asked for.
func NewSource(width, height, frameRate int) *Source {
	s := &Source{format: ggvd.FormatBGRX, width: width, height: height, closed: make(chan struct{})}
	if frameRate > 0 {
		s.interval = time.Second / time.Duration(frameRate)
	}
	return s
}

// ReadFrame lends the next picture, at its time.
func (s *Source) ReadFrame(ctx context.Context) (*ggvd.Frame, error) {
	s.mu.Lock()
	n := s.n
	s.n++
	if s.start.IsZero() {
		s.start = time.Now()
	}
	start := s.start
	s.mu.Unlock()
	pts := time.Duration(n) * s.interval
	if s.interval == 0 {
		pts = time.Duration(n) * time.Second / 30
	} else if wait := time.Until(start.Add(pts)); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.closed:
			return nil, ggvd.ErrClosed
		}
	}
	select {
	case <-s.closed:
		return nil, ggvd.ErrClosed
	default:
	}
	f := s.pool.Get(s.format, s.width, s.height)
	Draw(f, n)
	f.PTS = pts
	return f, nil
}

// Close ends the source.
func (s *Source) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}
