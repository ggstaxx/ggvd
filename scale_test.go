package ggvd_test

import (
	"testing"

	"github.com/ggstaxx/ggvd"
)

var planar = []ggvd.PixelFormat{ggvd.FormatI420, ggvd.FormatNV12, ggvd.FormatRGBA}

// TestScaleEven keeps a picture of one color as it is, at any size.
func TestScaleEven(t *testing.T) {
	for _, format := range planar {
		src := ggvd.NewFrame(format, 641, 359)
		for i := range src.Planes {
			for j := range src.Planes[i].Data {
				src.Planes[i].Data[j] = 255
				// The planes with more than one byte a sample.
				if format == ggvd.FormatRGBA || format == ggvd.FormatNV12 && i == 1 {
					src.Planes[i].Data[j] = byte(200 + 55*(j%2))
				}
			}
		}
		for _, size := range [][2]int{{320, 180}, {100, 56}, {641, 100}, {7, 5}, {1, 1}, {640, 358}} {
			dst := ggvd.NewFrame(format, size[0], size[1])
			if err := ggvd.Scale(dst, src); err != nil {
				t.Fatal(err)
			}
			for i, p := range dst.Planes {
				for j, v := range p.Data {
					if want := src.Planes[i].Data[j%2]; v != want {
						t.Fatalf("%v at %v: plane %d has %d at %d, want %d", format, size, i, v, j, want)
					}
				}
			}
		}
	}
}

func TestScaleAverages(t *testing.T) {
	src, dst := ggvd.NewFrame(ggvd.FormatI420, 4, 4), ggvd.NewFrame(ggvd.FormatI420, 2, 2)
	for y := range 4 {
		for x := range 4 {
			src.Planes[0].Data[y*src.Planes[0].Stride+x] = byte(10*x + 40*y)
		}
	}
	if err := ggvd.Scale(dst, src); err != nil {
		t.Fatal(err)
	}
	for i, want := range []byte{25, 45, 105, 125} {
		if got := dst.Planes[0].Data[i/2*dst.Planes[0].Stride+i%2]; got != want {
			t.Errorf("pixel %d is %d, want %d", i, got, want)
		}
	}
}

func TestTurn(t *testing.T) {
	for _, format := range planar {
		src := ggvd.NewFrame(format, 6, 4)
		for i := range src.Planes {
			for j := range src.Planes[i].Data {
				src.Planes[i].Data[j] = byte(j)
			}
		}
		once := ggvd.NewFrame(format, 4, 6)
		if err := ggvd.Turn(once, src, 90); err != nil {
			t.Fatal(err)
		}
		// The corner at the lower left comes to the upper left.
		if got, want := once.Planes[0].Data[0], src.Planes[0].Data[3*src.Planes[0].Stride]; got != want {
			t.Errorf("%v: the first is %d, want %d", format, got, want)
		}
		back, half, other := ggvd.NewFrame(format, 6, 4), ggvd.NewFrame(format, 6, 4), ggvd.NewFrame(format, 6, 4)
		for _, err := range []error{ggvd.Turn(back, once, 270), ggvd.Turn(half, once, 90), ggvd.Turn(other, src, 180)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		for i := range src.Planes {
			if string(back.Planes[i].Data) != string(src.Planes[i].Data) {
				t.Errorf("%v: plane %d is not itself after a turn and back", format, i)
			}
			if string(half.Planes[i].Data) != string(other.Planes[i].Data) {
				t.Errorf("%v: plane %d: two turns by 90 are not one by 180", format, i)
			}
		}
		if ggvd.Turn(src, src, 90) == nil || ggvd.Turn(back, src, 45) == nil {
			t.Errorf("%v: a turn that cannot be is done", format)
		}
	}
}

func BenchmarkScale(b *testing.B) {
	src, dst := ggvd.NewFrame(ggvd.FormatI420, 1920, 1080), ggvd.NewFrame(ggvd.FormatI420, 1100, 618)
	for b.Loop() {
		if err := ggvd.Scale(dst, src); err != nil {
			b.Fatal(err)
		}
	}
}
