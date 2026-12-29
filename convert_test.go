package ggvd

import (
	"math/rand/v2"
	"testing"
)

func fill(f *Frame, r, g, b uint8) {
	ri, bi := 2, 0
	if f.Format == FormatRGBA || f.Format == FormatRGBX {
		ri, bi = 0, 2
	}
	p := f.Planes[0]
	for y := range f.Height {
		row := p.Data[y*p.Stride:][:4*f.Width]
		for x := 0; x < len(row); x += 4 {
			row[x+ri], row[x+1], row[x+bi], row[x+3] = r, g, b, 0xff
		}
	}
}

func near(a, b uint8, by int) bool { return int(a)-int(b) <= by && int(b)-int(a) <= by }

func TestConvertKnownColors(t *testing.T) {
	cases := []struct {
		name    string
		color   Color
		r, g, b uint8
		y, u, v uint8
	}{
		{"709 white", Color{}, 255, 255, 255, 235, 128, 128},
		{"709 black", Color{}, 0, 0, 0, 16, 128, 128},
		{"709 red", Color{}, 255, 0, 0, 63, 102, 240},
		{"601 red", Color{Matrix: MatrixBT601}, 255, 0, 0, 81, 90, 240},
		{"601 blue", Color{Matrix: MatrixBT601}, 0, 0, 255, 41, 240, 110},
		{"709 full white", Color{FullRange: true}, 255, 255, 255, 255, 128, 128},
		{"601 full green", Color{Matrix: MatrixBT601, FullRange: true}, 0, 255, 0, 150, 44, 21},
	}
	for _, c := range cases {
		for _, format := range []PixelFormat{FormatI420, FormatNV12} {
			src := NewFrame(FormatBGRX, 7, 5)
			fill(src, c.r, c.g, c.b)
			dst := NewFrame(format, 7, 5)
			dst.Color = c.color
			if err := Convert(dst, src); err != nil {
				t.Fatal(err)
			}
			y, u, v := dst.Planes[0].Data[0], dst.Planes[1].Data[0], dst.Planes[1].Data[1]
			if format == FormatI420 {
				v = dst.Planes[2].Data[0]
			}
			if !near(y, c.y, 1) || !near(u, c.u, 1) || !near(v, c.v, 1) {
				t.Errorf("%s to %v: got %d %d %d, want %d %d %d", c.name, format, y, u, v, c.y, c.u, c.v)
			}
			back := NewFrame(FormatRGBA, 7, 5)
			if err := Convert(back, dst); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < len(back.Planes[0].Data); i += 4 {
				p := back.Planes[0].Data[i:]
				if !near(p[0], c.r, 3) || !near(p[1], c.g, 3) || !near(p[2], c.b, 3) || p[3] != 0xff {
					t.Fatalf("%s through %v: pixel %d is %v", c.name, format, i/4, p[:4])
				}
			}
		}
	}
}

func TestConvertI420AndNV12Agree(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, size := range [][2]int{{64, 64}, {65, 67}, {1, 1}, {130, 70}} {
		w, h := size[0], size[1]
		src := NewFrame(FormatRGBA, w, h)
		for i := range src.Planes[0].Data {
			src.Planes[0].Data[i] = uint8(rng.Uint32())
		}
		i420, nv12 := NewFrame(FormatI420, w, h), NewFrame(FormatNV12, w, h)
		if err := Convert(i420, src); err != nil {
			t.Fatal(err)
		}
		if err := Convert(nv12, src); err != nil {
			t.Fatal(err)
		}
		via := NewFrame(FormatNV12, w, h)
		if err := Convert(via, i420); err != nil {
			t.Fatal(err)
		}
		for p := range 2 {
			if string(via.Planes[p].Data) != string(nv12.Planes[p].Data) {
				t.Fatalf("%dx%d: plane %d differs between RGBA to NV12 and RGBA to I420 to NV12", w, h, p)
			}
		}
		again := NewFrame(FormatI420, w, h)
		if err := Convert(again, via); err != nil {
			t.Fatal(err)
		}
		for p := range 3 {
			if string(again.Planes[p].Data) != string(i420.Planes[p].Data) {
				t.Fatalf("%dx%d: plane %d differs after I420 to NV12 to I420", w, h, p)
			}
		}
	}
}

func TestConvertRGBOrders(t *testing.T) {
	src := NewFrame(FormatBGRA, 3, 2)
	for i := range src.Planes[0].Data {
		src.Planes[0].Data[i] = uint8(i + 1)
	}
	dst := NewFrame(FormatRGBA, 3, 2)
	if err := Convert(dst, src); err != nil {
		t.Fatal(err)
	}
	s, d := src.Planes[0].Data, dst.Planes[0].Data
	for i := 0; i < len(s); i += 4 {
		if d[i] != s[i+2] || d[i+1] != s[i+1] || d[i+2] != s[i] || d[i+3] != s[i+3] {
			t.Fatalf("pixel %d: %v from %v", i/4, d[i:i+4], s[i:i+4])
		}
	}
	src.Format = FormatBGRX
	if err := Convert(dst, src); err != nil {
		t.Fatal(err)
	}
	for i := 3; i < len(d); i += 4 {
		if d[i] != 0xff {
			t.Fatalf("alpha of pixel %d is %d after BGRX", i/4, d[i])
		}
	}
}

func TestConvertRefusesOtherSize(t *testing.T) {
	if err := Convert(NewFrame(FormatI420, 4, 4), NewFrame(FormatBGRA, 4, 6)); err == nil {
		t.Fatal("no error for frames of two sizes")
	}
}

func TestConvertPaddedStride(t *testing.T) {
	const w, h = 6, 4
	tight := NewFrame(FormatBGRX, w, h)
	for i := range tight.Planes[0].Data {
		tight.Planes[0].Data[i] = uint8(i * 7)
	}
	padded := &Frame{Format: FormatBGRX, Width: w, Height: h}
	padded.Planes[0] = Plane{Data: make([]byte, 40*h), Stride: 40}
	for y := range h {
		copy(padded.Planes[0].Data[y*40:], tight.Planes[0].Data[y*4*w:][:4*w])
	}
	a, b := NewFrame(FormatI420, w, h), NewFrame(FormatI420, w, h)
	if err := Convert(a, tight); err != nil {
		t.Fatal(err)
	}
	if err := Convert(b, padded); err != nil {
		t.Fatal(err)
	}
	for p := range 3 {
		if string(a.Planes[p].Data) != string(b.Planes[p].Data) {
			t.Fatalf("plane %d differs with a padded stride", p)
		}
	}
}

func BenchmarkConvertBGRXToI420(b *testing.B) { benchConvert(b, FormatBGRX, FormatI420) }
func BenchmarkConvertBGRXToNV12(b *testing.B) { benchConvert(b, FormatBGRX, FormatNV12) }
func BenchmarkConvertI420ToRGBA(b *testing.B) { benchConvert(b, FormatI420, FormatRGBA) }

func benchConvert(b *testing.B, from, to PixelFormat) {
	src, dst := NewFrame(from, 1920, 1080), NewFrame(to, 1920, 1080)
	for i := range src.Planes[0].Data {
		src.Planes[0].Data[i] = uint8(i * 31)
	}
	b.SetBytes(1920 * 1080)
	for b.Loop() {
		if err := Convert(dst, src); err != nil {
			b.Fatal(err)
		}
	}
}
