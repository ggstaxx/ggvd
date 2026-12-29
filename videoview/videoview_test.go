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
	// In a column: ggui 0.38.1 does not clean up a Custom that is all
	// there is under the root.
	p := probe(t, widget.Column(ggui.View(shown, func(on bool) ggui.Widget {
		if !on {
			return ggui.Empty()
		}
		return v.View(Options{})
	})), ggui.Sz(100, 100))
	p.Frame()
	if n := len(v.views); n != 1 {
		t.Fatalf("%d views mounted", n)
	}
	p.Port().Post(func(u ggui.UI) { u.Set(shown, false) })
	p.Frame()
	if n := len(v.views); n != 0 {
		t.Errorf("%d views after the view was unmounted", n)
	}
}
