package videoview

import (
	"sync"
	"testing"

	"github.com/ironpark/ggui"
	"github.com/ironpark/ggui/widget"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
)

func probe(t *testing.T, w ggui.Widget, size ggui.Size) *ggui.Probe {
	t.Helper()
	p := ggui.NewProbe(w, size)
	t.Cleanup(p.Close)
	return p
}

func frame(format ggvd.PixelFormat, w, h, n int) *ggvd.Frame {
	rgb := ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	ggvdtest.Draw(rgb, n)
	if format == ggvd.FormatBGRX {
		return rgb
	}
	f := ggvd.NewFrame(format, w, h)
	if err := ggvd.Convert(f, rgb); err != nil {
		panic(err)
	}
	return f
}

func TestSizeFollowsFrames(t *testing.T) {
	v := New()
	p := probe(t, widget.Center(v.View(Options{})), ggui.Sz(400, 400))
	if w, h := v.Size(); w != 0 || h != 0 {
		t.Errorf("a video without frames is %dx%d", w, h)
	}
	p.Frame()
	if err := v.Show(frame(ggvd.FormatI420, 320, 180, 0)); err != nil {
		t.Fatal(err)
	}
	if w, h := v.Size(); w != 320 || h != 180 {
		t.Errorf("after a frame of 320x180 the video is %dx%d", w, h)
	}
	// Larger than the room: made smaller, in its shape.
	if err := v.Show(frame(ggvd.FormatBGRX, 800, 400, 1)); err != nil {
		t.Fatal(err)
	}
	p.Frame()
	if w, h := v.Size(); w != 800 || h != 400 {
		t.Errorf("after a frame of 800x400 the video is %dx%d", w, h)
	}
}

func TestViewIsNamed(t *testing.T) {
	v := New()
	p := probe(t, v.View(Options{Alt: "Screen of Ada"}), ggui.Sz(400, 400))
	if err := v.Show(frame(ggvd.FormatBGRX, 64, 64, 0)); err != nil {
		t.Fatal(err)
	}
	p.Frame()
	if _, ok := p.FindSemantics(ggui.RoleImage, "Screen of Ada"); !ok {
		t.Error("the view is not an image of its name")
	}
}

func TestShowKeepsTheFrame(t *testing.T) {
	v := New()
	f := frame(ggvd.FormatBGRX, 512, 64, 3)
	if err := v.Show(f); err != nil {
		t.Fatal(err)
	}
	// What is shown is a copy, in red, green, blue.
	for i := range f.Planes[0].Data {
		f.Planes[0].Data[i] = 0
	}
	if got := ggvdtest.Number(v.front); got != 3 {
		t.Errorf("the picture shown is frame %d, want 3", got)
	}
	if v.front.Format != ggvd.FormatRGBA {
		t.Errorf("the picture shown is %v", v.front.Format)
	}
}

func TestShowRefusesWhatIsNotInMemory(t *testing.T) {
	v := New()
	f := &ggvd.Frame{Format: ggvd.FormatNV12, Width: 64, Height: 64, DMABuf: &ggvd.DMABuf{}}
	if err := v.Show(f); err == nil {
		t.Error("a frame in a DMA-BUF was shown")
	}
}

// Frames come from other goroutines while the window runs.
func TestShowFromGoroutines(t *testing.T) {
	v := New()
	p := probe(t, widget.Column(v.View(Options{}), v.View(Options{})), ggui.Sz(400, 400))
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for n := range 50 {
				size := 64 + 16*((g+n)%3)
				if err := v.Show(frame(ggvd.FormatI420, size, size, n)); err != nil {
					t.Error(err)
				}
				if n == 25 {
					v.Clear()
				}
			}
		})
	}
	for range 20 {
		p.Frame()
	}
	wg.Wait()
	p.Frame()
	if w, _ := v.Size(); w == 0 {
		t.Error("no picture after the frames")
	}
}

func TestViewLeavesItsVideo(t *testing.T) {
	v := New()
	shown := ggui.State(true)
	// At the root, under a ggui.View, which does not end the nodes of
	// what it builds: the view of a Video ends by itself.
	p := probe(t, ggui.View(shown, func(on bool) ggui.Widget {
		if !on {
			return ggui.Empty()
		}
		return v.View(Options{Alt: "Screen"})
	}), ggui.Sz(100, 100))
	if err := v.Show(frame(ggvd.FormatBGRX, 64, 64, 0)); err != nil {
		t.Fatal(err)
	}
	p.Frame()
	if n := len(v.views); n != 1 {
		t.Fatalf("%d views mounted", n)
	}
	p.Port().Post(func(u ggui.UI) { u.Set(shown, false) })
	p.Frame()
	if n := len(v.views); n != 0 {
		t.Errorf("%d views after the view was unmounted", n)
	}
	// The Video keeps its picture, and a view made later shows it.
	p.Port().Post(func(u ggui.UI) { u.Set(shown, true) })
	p.Frame()
	if n := len(v.views); n != 1 {
		t.Errorf("%d views after the view was mounted again", n)
	}
	if w, h := v.Size(); w != 64 || h != 64 {
		t.Errorf("the picture is %dx%d after the view was mounted again", w, h)
	}
	if _, ok := p.FindSemantics(ggui.RoleImage, "Screen"); !ok {
		t.Error("the view that was mounted again is not there")
	}
}

// released counts the times a frame is released.
func released(f *ggvd.Frame) *int {
	n := new(int)
	f.OnRelease(func(*ggvd.Frame) { *n++ })
	return n
}

func TestTakeCopiesAFrameInMemory(t *testing.T) {
	v := New()
	f := frame(ggvd.FormatBGRX, 512, 64, 5)
	n := released(f)
	if err := v.Take(f); err != nil {
		t.Fatal(err)
	}
	if *n != 1 {
		t.Errorf("the frame was released %d times, want once", *n)
	}
	if got := ggvdtest.Number(v.front); got != 5 {
		t.Errorf("the picture shown is frame %d, want 5", got)
	}
}

// A frame in GPU memory is kept until another takes its place.
func TestTakeHoldsAFrameOfTheGPU(t *testing.T) {
	const xr24 = 0x34325258
	gpu := func() (*ggvd.Frame, *int) {
		f := &ggvd.Frame{Format: ggvd.FormatBGRX, Width: 64, Height: 48, DMABuf: &ggvd.DMABuf{FourCC: xr24, Planes: []ggvd.DMABufPlane{{FD: -1, Stride: 256}}}}
		return f, released(f)
	}
	v := New()
	a, na := gpu()
	if err := v.Take(a); err != nil {
		t.Fatal(err)
	}
	if w, h := v.Size(); w != 64 || h != 48 {
		t.Errorf("the size is %dx%d", w, h)
	}
	b, nb := gpu()
	if err := v.Take(b); err != nil {
		t.Fatal(err)
	}
	if *na != 1 || *nb != 0 {
		t.Errorf("after the second frame the first was released %d times and the second %d", *na, *nb)
	}
	if err := v.Show(frame(ggvd.FormatBGRX, 64, 64, 0)); err != nil {
		t.Fatal(err)
	}
	if *nb != 1 {
		t.Errorf("after a frame was shown the one held was released %d times", *nb)
	}
	c, nc := gpu()
	v.Take(c)
	v.Clear()
	if *nc != 1 {
		t.Errorf("after Clear the frame held was released %d times", *nc)
	}
	if w, _ := v.Size(); w != 0 {
		t.Error("a size after Clear")
	}
}

// A window that cannot draw the memory of a frame shows its copy.
func TestViewCopiesWhatItCannotDraw(t *testing.T) {
	const xr24 = 0x34325258
	v := New()
	f := frame(ggvd.FormatBGRX, 512, 64, 7)
	f.DMABuf = &ggvd.DMABuf{FourCC: xr24, Planes: []ggvd.DMABufPlane{{FD: -1, Stride: 2048}}}
	n := released(f)
	if err := v.Take(f); err != nil {
		t.Fatal(err)
	}
	if *n != 0 {
		t.Fatal("the frame was released while it is the picture")
	}
	w := &view{video: v}
	v.mu.Lock()
	ok, old := w.adopt()
	v.mu.Unlock()
	old.Release()
	if ok {
		t.Fatal("a buffer was drawn without a GPU")
	}
	if *n != 1 {
		t.Errorf("the frame was released %d times, want once", *n)
	}
	if got := ggvdtest.Number(v.front); got != 7 {
		t.Errorf("the picture shown is frame %d, want 7", got)
	}
	// From then on frames are copied as they come.
	g := frame(ggvd.FormatBGRX, 512, 64, 8)
	g.DMABuf = f.DMABuf
	ng := released(g)
	v.Take(g)
	if *ng != 1 || ggvdtest.Number(v.front) != 8 {
		t.Errorf("the next frame was released %d times and the picture is frame %d", *ng, ggvdtest.Number(v.front))
	}
}
