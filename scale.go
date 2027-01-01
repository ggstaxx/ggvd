package ggvd

import (
	"fmt"
	"sync"
)

// samples is how the planes of a format are laid out: for each, the bytes
// of a sample, and how many pixels one stands for each way.
func (f PixelFormat) samples() [][2]int {
	switch f {
	case FormatI420:
		return [][2]int{{1, 1}, {1, 2}, {1, 2}}
	case FormatNV12:
		return [][2]int{{1, 1}, {2, 2}}
	}
	return [][2]int{{4, 1}}
}

// Scale draws src into dst, of the same format and of another size: each
// pixel of dst is the average of what it covers of src. It is for making a
// picture smaller before it is shown, or encoded; a GPU makes one larger
// better. Color and PTS are taken over.
func Scale(dst, src *Frame) error {
	if err := ready("Scale", dst, src); err != nil {
		return err
	}
	dst.PTS, dst.Color = src.PTS, src.Color
	for i, s := range src.Format.samples() {
		n, d := s[0], s[1]
		scalePlane(dst.Planes[i], src.Planes[i], n,
			(dst.Width+d-1)/d, (dst.Height+d-1)/d, (src.Width+d-1)/d, (src.Height+d-1)/d)
	}
	return nil
}

// ready is an error for frames that cannot be worked on together.
func ready(what string, dst, src *Frame) error {
	for _, f := range []*Frame{dst, src} {
		if err := f.Check(); err != nil {
			return err
		}
		if !f.InMemory() {
			return fmt.Errorf("ggvd: %s: a frame that is not in CPU memory", what)
		}
	}
	if dst.Format != src.Format {
		return fmt.Errorf("ggvd: %s: from %v to %v", what, src.Format, dst.Format)
	}
	return nil
}

// span is the samples of a source that one of the result covers, and how
// much of them, in parts of 1<<12 of the whole.
type span struct {
	from  int
	parts []uint32
}

const whole = 1 << 12

// spans are those of each of the n samples made of m.
func spans(n, m int) []span {
	out := make([]span, n)
	for i := range out {
		// In units of a sample of the source divided by n.
		a, b := i*m, (i+1)*m
		first, last := a/n, (b-1)/n
		s := span{from: first, parts: make([]uint32, last-first+1)}
		left := uint32(whole)
		for j := first; j <= last; j++ {
			cover := min(b, (j+1)*n) - max(a, j*n)
			part := uint32((cover*whole + m/2) / m)
			if part > left || j == last {
				part = left
			}
			s.parts[j-first] = part
			left -= part
		}
		out[i] = s
	}
	return out
}

func scalePlane(dst, src Plane, n, dw, dh, sw, sh int) {
	if dw == sw && dh == sh {
		copyPlane(dst, src, dw*n, dh)
		return
	}
	across, down := spans(dw, sw), spans(dh, sh)
	rows(dh, 1, func(y0, y1 int) {
		sum := make([]uint32, dw*n)
		for y := y0; y < y1; y++ {
			clear(sum)
			for i, part := range down[y].parts {
				line := src.Data[(down[y].from+i)*src.Stride:][:sw*n]
				if n == 1 {
					for x, s := range across {
						v := uint32(0)
						for k, b := range line[s.from : s.from+len(s.parts)] {
							v += uint32(b) * s.parts[k]
						}
						// Of 20 bits, and 24 after the next factor.
						sum[x] += v >> 4 * part >> 4
					}
					continue
				}
				for x, s := range across {
					for c := range n {
						v, at := uint32(0), s.from*n+c
						for _, p := range s.parts {
							v += uint32(line[at]) * p
							at += n
						}
						sum[x*n+c] += v >> 4 * part >> 4
					}
				}
			}
			to := dst.Data[y*dst.Stride:][:dw*n]
			for x, v := range sum {
				to[x] = uint8(min((v+1<<15)>>16, 255))
			}
		}
	})
}

// Turn draws src into dst, of the same format, turned clockwise by 90, 180
// or 270 degrees. For 90 and 270 dst is as wide as src is high. Color and
// PTS are taken over.
func Turn(dst, src *Frame, degrees int) error {
	if err := ready("Turn", dst, src); err != nil {
		return err
	}
	w, h := src.Width, src.Height
	switch degrees {
	case 90, 270:
		w, h = h, w
	case 180:
	default:
		return fmt.Errorf("ggvd: Turn: by %d degrees", degrees)
	}
	if dst.Width != w || dst.Height != h {
		return fmt.Errorf("ggvd: Turn: %dx%d turned by %d into %dx%d", src.Width, src.Height, degrees, dst.Width, dst.Height)
	}
	dst.PTS, dst.Color = src.PTS, src.Color
	var wait sync.WaitGroup
	for i, s := range src.Format.samples() {
		wait.Go(func() {
			n, d := s[0], s[1]
			turnPlane(dst.Planes[i], src.Planes[i], n, (w+d-1)/d, (h+d-1)/d, degrees)
		})
	}
	wait.Wait()
	return nil
}

// turnPlane fills a plane of w by h samples of n bytes.
func turnPlane(dst, src Plane, n, w, h, degrees int) {
	// Where the first sample of a row comes from, and how far it is to the
	// next one.
	from := func(y int) (at, step int) {
		switch degrees {
		case 90:
			return (w-1)*src.Stride + y*n, -src.Stride
		case 270:
			return (h - 1 - y) * n, src.Stride
		}
		return (h-1-y)*src.Stride + (w-1)*n, -n
	}
	rows(h, 1, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			to := dst.Data[y*dst.Stride:][:w*n]
			at, step := from(y)
			switch n {
			case 1:
				for x := range to {
					to[x] = src.Data[at]
					at += step
				}
			default:
				for x := 0; x < len(to); x += n {
					copy(to[x:x+n], src.Data[at:at+n])
					at += step
				}
			}
		}
	})
}
