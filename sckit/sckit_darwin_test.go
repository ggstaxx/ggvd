//go:build darwin && !ios && (amd64 || arm64)

package sckit

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/apple"
)

// The tests that capture need the permission to record the screen. The
// machines of GitHub have it. With GGVD_TEST_MAC_WINDOW naming the
// program built from testdata/window.m, they capture its window, whose
// colors they know:
//
//	clang -fobjc-arc -framework Cocoa sckit/testdata/window.m -o /tmp/ggvd-window
//	GGVD_TEST_MAC_WINDOW=/tmp/ggvd-window go test -v ./sckit

func allowed(t *testing.T) {
	t.Helper()
	if err := load(); err != nil {
		t.Skipf("no ScreenCaptureKit: %v", err)
	}
	if !Allowed() {
		t.Skip("this program is not allowed to record the screen: allow the terminal in System Settings, Privacy and Security, Screen Recording")
	}
}

// TestPermissionError holds that the error of a user who said no is
// told apart, with an error made as ScreenCaptureKit makes it.
func TestPermissionError(t *testing.T) {
	if err := load(); err != nil {
		t.Skipf("no ScreenCaptureKit: %v", err)
	}
	apple.Pool(func() {
		make := func(domain string, code int) error {
			e := objc.ID(objc.GetClass("NSError")).Send(sel("errorWithDomain:code:userInfo:"), apple.NSString(domain), code, objc.ID(0))
			return convert(apple.NSError(e))
		}
		if err := make(errorDomain, errorUserDeclined); !errors.Is(err, ErrPermission) {
			t.Errorf("the user declined: %v", err)
		} else {
			t.Log(err)
		}
		if err := make(errorDomain, -3802); err == nil || errors.Is(err, ErrPermission) {
			t.Errorf("another error of the stream: %v", err)
		}
		if err := make("NSCocoaErrorDomain", errorUserDeclined); err == nil || errors.Is(err, ErrPermission) {
			t.Errorf("the same number of another domain: %v", err)
		}
		if convert(nil) != nil {
			t.Error("no error became one")
		}
	})
}

func TestLists(t *testing.T) {
	allowed(t)
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	if len(displays) == 0 {
		t.Fatal("no display")
	}
	for _, d := range displays {
		t.Logf("display %+v", d)
		if d.Width <= 0 || d.Height <= 0 || d.PixelWidth < d.Width || d.PixelHeight < d.Height {
			t.Errorf("display %d has a size of %dx%d points and %dx%d pixels", d.ID, d.Width, d.Height, d.PixelWidth, d.PixelHeight)
		}
	}
	windows, err := Windows()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range windows {
		t.Logf("window %+v", w)
	}
	if len(windows) == 0 {
		t.Error("no window, though the desktop has some of its own")
	}
}

// fixture is the window of testdata/window.m.
type fixture struct {
	Window
	in    io.WriteCloser
	lines *bufio.Reader
}

func startFixture(t *testing.T) *fixture {
	t.Helper()
	allowed(t)
	program := os.Getenv("GGVD_TEST_MAC_WINDOW")
	if program == "" {
		t.Skip("GGVD_TEST_MAC_WINDOW does not name the program of testdata/window.m")
	}
	cmd := exec.Command(program)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})
	f := &fixture{in: in, lines: bufio.NewReader(out)}
	f.expect(t, "ready")
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		windows, err := Windows()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range windows {
			// It is listed before it is shown.
			if w.Title == "ggvd-test-window" && w.PID == cmd.Process.Pid && w.OnScreen && w.Width > 0 {
				f.Window = w
				t.Logf("the window: %+v", w)
				return f
			}
		}
		if time.Now().After(until) {
			for _, w := range windows {
				t.Logf("window %+v", w)
			}
			t.Fatal("the window of the test is not among the windows")
		}
	}
}

// expect waits for a line of the program.
func (f *fixture) expect(t *testing.T, want string) {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		line, _ := f.lines.ReadString('\n')
		got <- strings.TrimSpace(line)
	}()
	select {
	case line := <-got:
		if line != want {
			t.Fatalf("the window wrote %q, want %q", line, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the window did not write %q", want)
	}
}

// colorAt is which of the six colors of the window the pixel is: red,
// green, blue, yellow, magenta, cyan, or -1 for another.
func colorAt(f *ggvd.Frame, x, y int) int {
	if x < 0 || y < 0 || x >= f.Width || y >= f.Height {
		return -1
	}
	p := f.Planes[0].Data[y*f.Planes[0].Stride+x*4:]
	bit := func(v byte) int {
		switch {
		case v >= 200:
			return 1
		case v <= 55:
			return 0
		}
		return -100
	}
	switch bit(p[2])<<2 | bit(p[1])<<1 | bit(p[0]) {
	case 0b100:
		return 0
	case 0b010:
		return 1
	case 0b001:
		return 2
	case 0b110:
		return 3
	case 0b101:
		return 4
	case 0b011:
		return 5
	}
	return -1
}

func read(t *testing.T, s *Source) *ggvd.Frame {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	f, err := s.ReadFrame(ctx)
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if err := f.Check(); err != nil {
		t.Fatal(err)
	}
	return f
}

// order holds the colors of the frames to the order of the window: a
// frame has the color of the one before it, or the next of the six.
type order struct {
	last, changes, frames int
	lastPTS               time.Duration
}

func (o *order) add(t *testing.T, f *ggvd.Frame, color int) {
	t.Helper()
	if o.frames > 0 && f.PTS <= o.lastPTS {
		t.Errorf("frame %d is at %v, after one at %v", o.frames, f.PTS, o.lastPTS)
	}
	o.lastPTS = f.PTS
	if color < 0 {
		t.Fatalf("frame %d: the window is none of its colors", o.frames)
	}
	if o.frames > 0 && color != o.last {
		if color != (o.last+1)%6 {
			t.Errorf("frame %d: color %d after color %d", o.frames, color, o.last)
		}
		o.changes++
	}
	o.last = color
	o.frames++
}

// displayOf returns the display that holds the middle of w.
func displayOf(t *testing.T, w Window) Display {
	t.Helper()
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	cx, cy := w.X+w.Width/2, w.Y+w.Height/2
	for _, d := range displays {
		if cx >= d.X && cx < d.X+d.Width && cy >= d.Y && cy < d.Y+d.Height {
			return d
		}
	}
	t.Fatalf("no display holds window %+v among %+v", w, displays)
	return Display{}
}

func TestDisplay(t *testing.T) {
	w := startFixture(t)
	d := displayOf(t, w.Window)
	scale := d.PixelWidth / d.Width
	s, err := Open(Options{Display: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The middle of the window, in the pixels of the display.
	x, y := (w.X-d.X+w.Width/2)*scale, (w.Y-d.Y+w.Height/2)*scale
	var o order
	whole := 0
	for start := time.Now(); time.Since(start) < 3*time.Second; {
		f := read(t, s)
		if f.Width != d.PixelWidth || f.Height != d.PixelHeight || f.Format != ggvd.FormatBGRX {
			t.Fatalf("a frame of %v %dx%d for a display of %dx%d", f.Format, f.Width, f.Height, d.PixelWidth, d.PixelHeight)
		}
		if f.CVPixelBuffer != 0 {
			whole++
		}
		if o.frames == 0 {
			p := f.Planes[0].Data[y*f.Planes[0].Stride+x*4:]
			t.Logf("the first frame: %dx%d at %v, the middle of the window is %d %d %d", f.Width, f.Height, f.PTS, p[2], p[1], p[0])
		}
		o.add(t, f, colorAt(f, x, y))
		// Outside the window is not the window.
		if c := colorAt(f, x, (w.Y-d.Y+w.Height+20)*scale); c == o.last && o.frames == 1 {
			t.Logf("below the window the display has the color of the window")
		}
		f.Release()
	}
	t.Logf("%d frames in 3 s, %d changes of color, the last frame at %v", o.frames, o.changes, o.lastPTS)
	if o.changes < 8 {
		t.Errorf("%d changes of color in 3 s of a window that has 15", o.changes)
	}
	if whole != o.frames {
		t.Errorf("%d of %d frames have their buffer of the system", whole, o.frames)
	}
}

// Without a display or a window, it is the display with the menu bar,
// which is where the coordinates start.
func TestMainDisplay(t *testing.T) {
	allowed(t)
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f := read(t, s)
	defer f.Release()
	for _, d := range displays {
		if d.X == 0 && d.Y == 0 {
			if f.Width != d.PixelWidth || f.Height != d.PixelHeight {
				t.Errorf("a frame of %dx%d, the main display has %dx%d", f.Width, f.Height, d.PixelWidth, d.PixelHeight)
			}
			return
		}
	}
	t.Errorf("no display starts at 0,0: %+v", displays)
}

func TestWindow(t *testing.T) {
	w := startFixture(t)
	debug.Store(true)
	defer debug.Store(false)
	s, err := Open(Options{Window: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	scale := int(s.scale)
	t.Logf("%v pixels in a point", s.scale)

	// every holds that the frame is one color at its corners and in its
	// middle, and returns it.
	every := func(f *ggvd.Frame) int {
		c := colorAt(f, f.Width/2, f.Height/2)
		for _, at := range [][2]int{{2, 2}, {f.Width - 3, 2}, {2, f.Height - 3}, {f.Width - 3, f.Height - 3}} {
			if got := colorAt(f, at[0], at[1]); got != c {
				p := f.Planes[0].Data[at[1]*f.Planes[0].Stride+at[0]*4:]
				t.Errorf("a frame of %dx%d has color %d in its middle and %d (%d %d %d) at %v", f.Width, f.Height, c, got, p[2], p[1], p[0], at)
			}
		}
		return c
	}
	var o order
	for start := time.Now(); time.Since(start) < 2*time.Second; {
		f := read(t, s)
		if f.Width != w.Width*scale || f.Height != w.Height*scale {
			t.Fatalf("a frame of %dx%d for a window of %dx%d points", f.Width, f.Height, w.Width, w.Height)
		}
		o.add(t, f, every(f))
		f.Release()
	}
	t.Logf("%d frames in 2 s, %d changes of color", o.frames, o.changes)
	if o.changes < 5 {
		t.Errorf("%d changes of color in 2 s of a window that has 10", o.changes)
	}

	// The window grows, and then shrinks: the frames follow.
	for _, size := range [][2]int{{520, 360}, {300, 200}} {
		if _, err := io.WriteString(w.in, "size "+itoa(size[0])+" "+itoa(size[1])+"\n"); err != nil {
			t.Fatal(err)
		}
		w.expect(t, "size "+itoa(size[0])+" "+itoa(size[1]))
		other := 0
		for until := time.Now().Add(10 * time.Second); ; other++ {
			f := read(t, s)
			if f.Width == size[0]*scale && f.Height == size[1]*scale {
				every(f)
				f.Release()
				break
			}
			f.Release()
			if time.Now().After(until) {
				t.Fatalf("no frame of %dx%d points after the window took that size: the last is %dx%d", size[0], size[1], f.Width, f.Height)
			}
		}
		// And stay that size, in the colors of the window.
		var o order
		for start := time.Now(); time.Since(start) < time.Second; {
			f := read(t, s)
			if f.Width != size[0]*scale || f.Height != size[1]*scale {
				t.Fatalf("a frame of %dx%d after the window took %dx%d points", f.Width, f.Height, size[0], size[1])
			}
			o.add(t, f, every(f))
			f.Release()
		}
		t.Logf("%dx%d points: %d frames of other sizes first, then %d frames in 1 s with %d changes of color", size[0], size[1], other, o.frames, o.changes)
		if o.changes < 2 {
			t.Errorf("%d changes of color in 1 s after the change of size", o.changes)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// TestCursor holds that the pointer is in the frames when it is asked
// for, and not when it is not.
func TestCursor(t *testing.T) {
	w := startFixture(t)
	d := displayOf(t, w.Window)
	scale := d.PixelWidth / d.Width
	// A CGPoint is passed as its two numbers are.
	var warp func(x, y float64) int32
	if err := apple.Register(&warp, apple.CoreGraphics, "CGWarpMouseCursorPosition"); err != nil {
		t.Fatal(err)
	}
	// The pointer goes to the middle of the window.
	px, py := w.X+w.Width/2, w.Y+w.Height/2
	if st := warp(float64(px), float64(py)); st != 0 {
		t.Fatalf("CGWarpMouseCursorPosition: %d", st)
	}
	// foreign counts the pixels around the pointer that are not the
	// color of the window, in the frame with the most of them.
	foreign := func(cursor bool) int {
		s, err := Open(Options{Display: d.ID, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		most := 0
		for start := time.Now(); time.Since(start) < 1500*time.Millisecond; {
			f := read(t, s)
			corner := colorAt(f, (w.X-d.X+5)*scale, (w.Y-d.Y+5)*scale)
			n := 0
			for y := (py - d.Y - 4) * scale; y < (py-d.Y+28)*scale; y++ {
				for x := (px - d.X - 4) * scale; x < (px-d.X+24)*scale; x++ {
					if colorAt(f, x, y) != corner {
						n++
					}
				}
			}
			most = max(most, n)
			f.Release()
		}
		return most
	}
	with, without := foreign(true), foreign(false)
	t.Logf("pixels around the pointer that are not the window: %d with the pointer, %d without", with, without)
	if without != 0 {
		t.Errorf("%d pixels of something over the window without the pointer", without)
	}
	if with == 0 {
		t.Error("no pointer in the frames that were to have it")
	}
}

// TestKeepAndClose holds that a few frames can be kept while more are
// read, that Close ends a read that waits, and that a frame outlives
// its source.
func TestKeepAndClose(t *testing.T) {
	startFixture(t)
	s, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	var kept []*ggvd.Frame
	for range 3 {
		kept = append(kept, read(t, s))
	}
	for range 10 {
		read(t, s).Release()
	}
	sum := func(f *ggvd.Frame) (n uint64) {
		for _, b := range f.Planes[0].Data {
			n += uint64(b)
		}
		return n
	}
	before := sum(kept[0])
	for _, f := range kept[1:] {
		f.Release()
	}

	done := make(chan error, 1)
	go func() {
		for {
			f, err := s.ReadFrame(context.Background())
			if err != nil {
				done <- err
				return
			}
			f.Release()
		}
	}()
	time.Sleep(200 * time.Millisecond)
	if err := s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ggvd.ErrClosed) {
			t.Errorf("a read that Close ended: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not end ReadFrame")
	}
	if _, err := s.ReadFrame(context.Background()); !errors.Is(err, ggvd.ErrClosed) {
		t.Errorf("ReadFrame after Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("a second Close: %v", err)
	}
	if after := sum(kept[0]); after != before {
		t.Errorf("a frame that was kept changed after Close: %d, was %d", after, before)
	}
	kept[0].Release()
	_ = unsafe.Pointer(nil)
}

func TestOpenNothing(t *testing.T) {
	allowed(t)
	if s, err := Open(Options{Window: 0x7ffffff0}); err == nil {
		s.Close()
		t.Error("a window that is not there was opened")
	} else {
		t.Log(err)
	}
	if s, err := Open(Options{Display: 0x7ffffff0}); err == nil {
		s.Close()
		t.Error("a display that is not there was opened")
	}
	if s, err := Open(Options{Display: 1, Window: 1}); err == nil {
		s.Close()
		t.Error("a display and a window were opened as one")
	}
}
