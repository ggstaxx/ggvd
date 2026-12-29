package ggvd

import "testing"

func TestNewFramePlanes(t *testing.T) {
	cases := []struct {
		format PixelFormat
		w, h   int
		sizes  []int
	}{
		{FormatBGRA, 5, 3, []int{60}},
		{FormatI420, 5, 3, []int{15, 6, 6}},
		{FormatNV12, 5, 3, []int{15, 12}},
		{FormatNV12, 4, 4, []int{16, 8}},
	}
	for _, c := range cases {
		f := NewFrame(c.format, c.w, c.h)
		if err := f.Check(); err != nil {
			t.Errorf("%v %dx%d: %v", c.format, c.w, c.h, err)
		}
		for i, want := range c.sizes {
			if got := len(f.Planes[i].Data); got != want {
				t.Errorf("%v %dx%d: plane %d has %d bytes, want %d", c.format, c.w, c.h, i, got, want)
			}
		}
	}
}

func TestCheck(t *testing.T) {
	f := NewFrame(FormatI420, 8, 8)
	f.Planes[2].Data = f.Planes[2].Data[:15]
	if f.Check() == nil {
		t.Error("no error for a short plane")
	}
	if (&Frame{Width: 8, Height: 8}).Check() == nil {
		t.Error("no error for a frame without pixels")
	}
	gpu := &Frame{Width: 8, Height: 8, DMABuf: &DMABuf{Planes: []DMABufPlane{{FD: 3}}}}
	if err := gpu.Check(); err != nil {
		t.Errorf("a frame in GPU memory: %v", err)
	}
}

func TestReleaseOnce(t *testing.T) {
	n := 0
	f := NewFrame(FormatBGRA, 1, 1).OnRelease(func(*Frame) { n++ })
	f.Release()
	f.Release()
	(*Frame)(nil).Release()
	if n != 1 {
		t.Fatalf("released %d times", n)
	}
}

func TestPoolReuses(t *testing.T) {
	var p Pool
	a := p.Get(FormatI420, 16, 16)
	a.PTS = 5
	a.Release()
	b := p.Get(FormatI420, 16, 16)
	if a != b {
		t.Error("a released frame was not lent again")
	}
	if b.PTS != 0 {
		t.Error("a frame lent again kept its time")
	}
	b.Release()
	c := p.Get(FormatI420, 32, 16)
	if c == a || c.Width != 32 {
		t.Error("a frame of another size was lent")
	}
	if p.Get(FormatI420, 16, 16) == a {
		t.Error("a frame of a size left behind was kept")
	}
}

func TestFourCC(t *testing.T) {
	for f := FormatBGRA; f <= FormatNV12; f++ {
		if FormatFromFourCC(f.FourCC()) != f {
			t.Errorf("%v does not come back from its code", f)
		}
	}
	if FormatFromFourCC(0) != FormatUnknown {
		t.Error("code zero names a format")
	}
}
