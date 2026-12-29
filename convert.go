package ggvd

import (
	"fmt"
	"runtime"
	"sync"
)

// Convert writes the picture of src into dst in the format of dst. Both
// are in CPU memory and of the same size. A luma and chroma frame is read,
// or written, as its Color says, and chroma is sited between the pixels it
// covers. An alpha that src does not have is written opaque.
//
// The rows are shared between the processors, so a call is quick but takes
// all of them for its time.
func Convert(dst, src *Frame) error {
	if err := src.Check(); err != nil {
		return err
	}
	if err := dst.Check(); err != nil {
		return err
	}
	if !src.InMemory() || !dst.InMemory() {
		return fmt.Errorf("ggvd: Convert takes frames in CPU memory")
	}
	if src.Width != dst.Width || src.Height != dst.Height {
		return fmt.Errorf("ggvd: Convert from %dx%d to %dx%d", src.Width, src.Height, dst.Width, dst.Height)
	}
	dst.PTS = src.PTS
	w, h := src.Width, src.Height
	switch {
	case src.Format.IsRGB() && dst.Format.IsRGB():
		swap := redFirst(src.Format) != redFirst(dst.Format)
		opaque := !hasAlpha(src.Format) || !hasAlpha(dst.Format)
		rows(h, 1, func(y0, y1 int) { copyRGB(dst, src, w, y0, y1, swap, opaque) })
	case src.Format.IsRGB():
		rows(h, 2, func(y0, y1 int) { rgbToYUV(dst, src, w, h, y0, y1) })
	case dst.Format.IsRGB():
		rows(h, 2, func(y0, y1 int) { yuvToRGB(dst, src, w, y0, y1) })
	default:
		dst.Color = src.Color
		copyYUV(dst, src, w, h)
	}
	return nil
}

func redFirst(f PixelFormat) bool { return f == FormatRGBA || f == FormatRGBX }
func hasAlpha(f PixelFormat) bool { return f == FormatRGBA || f == FormatBGRA }

// rows calls fn for bands of the rows 0 to h, each a multiple of step
// rows but for the last, on as many goroutines as there are processors.
func rows(h, step int, fn func(y0, y1 int)) {
	n := runtime.GOMAXPROCS(0)
	band := (h/n + step) / step * step
	if n == 1 || h < 64 {
		fn(0, h)
		return
	}
	var wg sync.WaitGroup
	for y := 0; y < h; y += band {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(y, min(y+band, h))
		}()
	}
	wg.Wait()
}

func copyRGB(dst, src *Frame, w, y0, y1 int, swap, opaque bool) {
	for y := y0; y < y1; y++ {
		s := src.Planes[0].Data[y*src.Planes[0].Stride:][:4*w]
		d := dst.Planes[0].Data[y*dst.Planes[0].Stride:][:4*w]
		if !swap && !opaque {
			copy(d, s)
			continue
		}
		for x := 0; x+3 < len(s); x += 4 {
			a := s[x+3]
			if opaque {
				a = 0xff
			}
			if swap {
				d[x], d[x+1], d[x+2], d[x+3] = s[x+2], s[x+1], s[x], a
			} else {
				d[x], d[x+1], d[x+2], d[x+3] = s[x], s[x+1], s[x+2], a
			}
		}
	}
}

// forward holds what turns red, green and blue into luma and chroma, in
// units of 1/256: the three weights of each, and the luma offset.
type forward struct {
	yr, yg, yb int32
	ur, ug, ub int32
	vr, vg, vb int32
	y0         int32
}

func forwardOf(c Color) forward {
	switch {
	case c.Matrix == MatrixBT601 && c.FullRange:
		return forward{77, 150, 29, -43, -85, 128, 128, -107, -21, 0}
	case c.Matrix == MatrixBT601:
		return forward{66, 129, 25, -38, -74, 112, 112, -94, -18, 16}
	case c.FullRange:
		return forward{54, 183, 19, -29, -99, 128, 128, -116, -12, 0}
	}
	return forward{47, 157, 16, -26, -86, 112, 112, -102, -10, 16}
}

func rgbToYUV(dst, src *Frame, w, h, y0, y1 int) {
	k := forwardOf(dst.Color)
	ri, bi := 2, 0
	if redFirst(src.Format) {
		ri, bi = 0, 2
	}
	sp, yp := src.Planes[0], dst.Planes[0]
	nv12 := dst.Format == FormatNV12
	for y := y0; y < y1; y += 2 {
		s0 := sp.Data[y*sp.Stride:][:4*w]
		s1 := s0
		d0 := yp.Data[y*yp.Stride:][:w]
		d1 := d0
		if y+1 < h {
			s1 = sp.Data[(y+1)*sp.Stride:][:4*w]
			d1 = yp.Data[(y+1)*yp.Stride:][:w]
		}
		var du, dv []byte
		cw := (w + 1) / 2
		if nv12 {
			du = dst.Planes[1].Data[y/2*dst.Planes[1].Stride:][:2*cw]
		} else {
			du = dst.Planes[1].Data[y/2*dst.Planes[1].Stride:][:cw]
			dv = dst.Planes[2].Data[y/2*dst.Planes[2].Stride:][:cw]
		}
		for x := 0; x < w; x += 2 {
			o := 4 * x
			o1 := o
			if x+1 < w {
				o1 = o + 4
			}
			r00, g00, b00 := int32(s0[o+ri]), int32(s0[o+1]), int32(s0[o+bi])
			r01, g01, b01 := int32(s0[o1+ri]), int32(s0[o1+1]), int32(s0[o1+bi])
			r10, g10, b10 := int32(s1[o+ri]), int32(s1[o+1]), int32(s1[o+bi])
			r11, g11, b11 := int32(s1[o1+ri]), int32(s1[o1+1]), int32(s1[o1+bi])
			d0[x] = uint8((k.yr*r00+k.yg*g00+k.yb*b00+128)>>8 + k.y0)
			d1[x] = uint8((k.yr*r10+k.yg*g10+k.yb*b10+128)>>8 + k.y0)
			if x+1 < w {
				d0[x+1] = uint8((k.yr*r01+k.yg*g01+k.yb*b01+128)>>8 + k.y0)
				d1[x+1] = uint8((k.yr*r11+k.yg*g11+k.yb*b11+128)>>8 + k.y0)
			}
			r := r00 + r01 + r10 + r11
			g := g00 + g01 + g10 + g11
			b := b00 + b01 + b10 + b11
			u := clamp8((k.ur*r+k.ug*g+k.ub*b+512)>>10 + 128)
			v := clamp8((k.vr*r+k.vg*g+k.vb*b+512)>>10 + 128)
			if nv12 {
				du[x], du[x+1] = u, v
			} else {
				du[x/2], dv[x/2] = u, v
			}
		}
	}
}

func clamp8(v int32) uint8 {
	if uint32(v) > 255 {
		if v < 0 {
			return 0
		}
		return 255
	}
	return uint8(v)
}

// inverse holds what turns luma and chroma into red, green and blue, in
// units of 1/256.
type inverse struct {
	y, y0          int32
	rv, gu, gv, bu int32
}

func inverseOf(c Color) inverse {
	switch {
	case c.Matrix == MatrixBT601 && c.FullRange:
		return inverse{256, 0, 359, -88, -183, 454}
	case c.Matrix == MatrixBT601:
		return inverse{298, 16, 409, -100, -208, 516}
	case c.FullRange:
		return inverse{256, 0, 403, -48, -120, 475}
	}
	return inverse{298, 16, 459, -55, -136, 541}
}

func yuvToRGB(dst, src *Frame, w, y0, y1 int) {
	k := inverseOf(src.Color)
	ri, bi := 2, 0
	if redFirst(dst.Format) {
		ri, bi = 0, 2
	}
	nv12 := src.Format == FormatNV12
	yp, dp := src.Planes[0], dst.Planes[0]
	cw := (w + 1) / 2
	for y := y0; y < y1; y++ {
		sy := yp.Data[y*yp.Stride:][:w]
		d := dp.Data[y*dp.Stride:][:4*w]
		var su, sv []byte
		if nv12 {
			su = src.Planes[1].Data[y/2*src.Planes[1].Stride:][:2*cw]
		} else {
			su = src.Planes[1].Data[y/2*src.Planes[1].Stride:][:cw]
			sv = src.Planes[2].Data[y/2*src.Planes[2].Stride:][:cw]
		}
		for x := 0; x < w; x++ {
			var u, v int32
			if nv12 {
				u, v = int32(su[x&^1])-128, int32(su[x|1])-128
			} else {
				u, v = int32(su[x/2])-128, int32(sv[x/2])-128
			}
			c := k.y*(int32(sy[x])-k.y0) + 128
			o := 4 * x
			d[o+ri] = clamp8((c + k.rv*v) >> 8)
			d[o+1] = clamp8((c + k.gu*u + k.gv*v) >> 8)
			d[o+bi] = clamp8((c + k.bu*u) >> 8)
			d[o+3] = 0xff
		}
	}
}

func copyYUV(dst, src *Frame, w, h int) {
	copyPlane(dst.Planes[0], src.Planes[0], w, h)
	cw, ch := (w+1)/2, (h+1)/2
	if src.Format == dst.Format {
		for i := 1; i < src.Format.Planes(); i++ {
			stride, _ := src.Format.planeSize(i, w, h)
			copyPlane(dst.Planes[i], src.Planes[i], stride, ch)
		}
		return
	}
	for y := range ch {
		if src.Format == FormatI420 {
			u := src.Planes[1].Data[y*src.Planes[1].Stride:][:cw]
			v := src.Planes[2].Data[y*src.Planes[2].Stride:][:cw]
			d := dst.Planes[1].Data[y*dst.Planes[1].Stride:][:2*cw]
			for x := range cw {
				d[2*x], d[2*x+1] = u[x], v[x]
			}
			continue
		}
		s := src.Planes[1].Data[y*src.Planes[1].Stride:][:2*cw]
		u := dst.Planes[1].Data[y*dst.Planes[1].Stride:][:cw]
		v := dst.Planes[2].Data[y*dst.Planes[2].Stride:][:cw]
		for x := range cw {
			u[x], v[x] = s[2*x], s[2*x+1]
		}
	}
}

func copyPlane(dst, src Plane, bytes, rows int) {
	if dst.Stride == src.Stride {
		copy(dst.Data, src.Data[:min(len(src.Data), src.Stride*(rows-1)+bytes)])
		return
	}
	for y := range rows {
		copy(dst.Data[y*dst.Stride:][:bytes], src.Data[y*src.Stride:][:bytes])
	}
}
