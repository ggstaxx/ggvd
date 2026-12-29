//go:build windows && (amd64 || arm64)

package wgc

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
)

// The tests capture a window that they show themselves: one color all
// over, the next of six every fifth of a second.

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")

	procGetModuleHandle  = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassEx  = user32.NewProc("RegisterClassExW")
	procCreateWindowEx   = user32.NewProc("CreateWindowExW")
	procDefWindowProc    = user32.NewProc("DefWindowProcW")
	procGetMessage       = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessage  = user32.NewProc("DispatchMessageW")
	procPostMessage      = user32.NewProc("PostMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procSetTimer         = user32.NewProc("SetTimer")
	procInvalidateRect   = user32.NewProc("InvalidateRect")
	procBeginPaint       = user32.NewProc("BeginPaint")
	procEndPaint         = user32.NewProc("EndPaint")
	procGetClientRect    = user32.NewProc("GetClientRect")
	procFillRect         = user32.NewProc("FillRect")
	procSetWindowPos     = user32.NewProc("SetWindowPos")
	procSetCursorPos     = user32.NewProc("SetCursorPos")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
)

// The colors of the window as Windows writes them, red in the low
// byte: red, green, blue, yellow, magenta, cyan.
var colors = [6]uintptr{0x0000ff, 0x00ff00, 0xff0000, 0x00ffff, 0xff00ff, 0xffff00}

var colorIndex atomic.Int64

// windowProc is the window of the test.
var windowProc = syscall.NewCallback(func(window, message, w, l uintptr) uintptr {
	switch message {
	case 0x0113: // WM_TIMER
		colorIndex.Add(1)
		procInvalidateRect.Call(window, 0, 0)
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x000f: // WM_PAINT
		var paint [128]byte
		dc, _, _ := procBeginPaint.Call(window, uintptr(unsafe.Pointer(&paint[0])))
		var r rect
		procGetClientRect.Call(window, uintptr(unsafe.Pointer(&r)))
		brush, _, _ := procCreateSolidBrush.Call(colors[colorIndex.Load()%6])
		procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
		procDeleteObject.Call(brush)
		procEndPaint.Call(window, uintptr(unsafe.Pointer(&paint[0])))
		return 0
	case 0x0010: // WM_CLOSE
		procDestroyWindow.Call(window)
		return 0
	case 0x0002: // WM_DESTROY
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(window, message, w, l)
	return r
})

// windowClass is WNDCLASSEXW.
type windowClass struct {
	size, style             uint32
	proc                    uintptr
	classExtra, windowExtra int32
	instance, icon, cursor  uintptr
	background              uintptr
	menu, name              *uint16
	smallIcon               uintptr
}

// message is MSG.
type message struct {
	window  uintptr
	message uint32
	w, l    uintptr
	time    uint32
	x, y    int32
	private uint32
}

var classOnce atomic.Bool

// show shows the window of the test, and takes it away when the test is
// over.
func show(t *testing.T) Window {
	t.Helper()
	if err := load(); err != nil {
		t.Skipf("no capture here: %v", err)
	}
	type made struct {
		window uintptr
		err    error
	}
	ready := make(chan made, 1)
	gone := make(chan struct{})
	go func() {
		// A window belongs to the thread that made it, which reads its
		// messages.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(gone)
		instance, _, _ := procGetModuleHandle.Call(0)
		name, _ := syscall.UTF16PtrFromString("ggvd-test-class")
		title, _ := syscall.UTF16PtrFromString("ggvd-test-window")
		if classOnce.CompareAndSwap(false, true) {
			class := windowClass{proc: windowProc, instance: instance, name: name}
			class.size = uint32(unsafe.Sizeof(class))
			if atom, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
				ready <- made{err: err}
				return
			}
		}
		// WS_EX_TOPMOST; WS_POPUP and WS_VISIBLE. A tool window, which
		// has no button in the taskbar, is not captured.
		window, _, err := procCreateWindowEx.Call(0x8, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)), 0x80000000|0x10000000, 100, 100, 400, 300, 0, 0, instance, 0)
		if window == 0 {
			ready <- made{err: err}
			return
		}
		procSetTimer.Call(window, 1, 200, 0)
		ready <- made{window: window}
		var m message
		for {
			got, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(got) <= 0 {
				return
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	m := <-ready
	if m.err != nil {
		t.Fatalf("the window of the test: %v", m.err)
	}
	t.Cleanup(func() {
		procPostMessage.Call(m.window, 0x0010, 0, 0)
		select {
		case <-gone:
		case <-time.After(5 * time.Second):
			t.Error("the window of the test did not close")
		}
	})
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		windows, err := Windows()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range windows {
			if w.ID == m.window {
				if w.Title != "ggvd-test-window" || w.PID != os.Getpid() || w.Width != 400 || w.Height != 300 {
					t.Errorf("the window of the test is listed as %+v", w)
				}
				t.Logf("the window: %+v", w)
				return w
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

// colorAt is which of the six colors of the window the pixel is, or -1
// for another.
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

// order holds the colors of the frames to the order of the window.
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

func TestLists(t *testing.T) {
	if err := load(); err != nil {
		t.Skipf("no capture here: %v", err)
	}
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	primary := 0
	for _, d := range displays {
		t.Logf("display %+v", d)
		if d.Width <= 0 || d.Height <= 0 || d.Name == "" {
			t.Errorf("display %+v", d)
		}
		if d.Primary {
			primary++
		}
	}
	if len(displays) == 0 || primary != 1 {
		t.Errorf("%d displays, %d of them the main one", len(displays), primary)
	}
	windows, err := Windows()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range windows {
		t.Logf("window %+v", w)
	}
}

func TestDisplay(t *testing.T) {
	w := show(t)
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	d := displays[0]
	s, err := Open(Options{Display: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x, y := w.X-d.X+w.Width/2, w.Y-d.Y+w.Height/2
	var o order
	for start := time.Now(); time.Since(start) < 3*time.Second; {
		f := read(t, s)
		if f.Width != d.Width || f.Height != d.Height || f.Format != ggvd.FormatBGRX {
			t.Fatalf("a frame of %v %dx%d for a display of %dx%d", f.Format, f.Width, f.Height, d.Width, d.Height)
		}
		if o.frames == 0 {
			p := f.Planes[0].Data[y*f.Planes[0].Stride+x*4:]
			t.Logf("the first frame: %dx%d at %v, the middle of the window is %d %d %d", f.Width, f.Height, f.PTS, p[2], p[1], p[0])
		}
		o.add(t, f, colorAt(f, x, y))
		f.Release()
	}
	t.Logf("%d frames in 3 s, %d changes of color, the last frame at %v", o.frames, o.changes, o.lastPTS)
	if o.changes < 8 {
		t.Errorf("%d changes of color in 3 s of a window that has 15", o.changes)
	}
	// The main display, when none is named.
	main, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := read(t, main)
	if f.Width <= 0 || f.Height <= 0 {
		t.Errorf("a frame of %dx%d of the main display", f.Width, f.Height)
	}
	f.Release()
	main.Close()
}

func TestWindow(t *testing.T) {
	w := show(t)
	s, err := Open(Options{Window: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// every holds that the frame is one color near its corners and in
	// its middle, and returns it. The border that Windows draws around
	// what is captured, where it cannot be switched off, is at the
	// very edge.
	every := func(f *ggvd.Frame) int {
		c := colorAt(f, f.Width/2, f.Height/2)
		for _, at := range [][2]int{{8, 8}, {f.Width - 9, 8}, {8, f.Height - 9}, {f.Width - 9, f.Height - 9}} {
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
		if f.Width != w.Width || f.Height != w.Height {
			t.Fatalf("a frame of %dx%d for a window of %dx%d", f.Width, f.Height, w.Width, w.Height)
		}
		if o.frames == 0 {
			p := f.Planes[0].Data
			t.Logf("the first frame: %dx%d, its corner is %d %d %d", f.Width, f.Height, p[2], p[1], p[0])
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
		// SWP_NOMOVE, SWP_NOZORDER and SWP_NOACTIVATE.
		if ok, _, err := procSetWindowPos.Call(w.ID, 0, 0, 0, uintptr(size[0]), uintptr(size[1]), 0x2|0x4|0x10); ok == 0 {
			t.Fatalf("SetWindowPos: %v", err)
		}
		other := 0
		for until := time.Now().Add(10 * time.Second); ; other++ {
			f := read(t, s)
			if f.Width == size[0] && f.Height == size[1] {
				f.Release()
				break
			}
			f.Release()
			if time.Now().After(until) {
				t.Fatalf("no frame of %dx%d after the window took that size: the last is %dx%d", size[0], size[1], f.Width, f.Height)
			}
		}
		var o order
		for start := time.Now(); time.Since(start) < time.Second; {
			f := read(t, s)
			if f.Width != size[0] || f.Height != size[1] {
				t.Fatalf("a frame of %dx%d after the window took %dx%d", f.Width, f.Height, size[0], size[1])
			}
			o.add(t, f, every(f))
			f.Release()
		}
		t.Logf("%dx%d: %d frames of other sizes first, then %d frames in 1 s with %d changes of color", size[0], size[1], other, o.frames, o.changes)
		if o.changes < 2 {
			t.Errorf("%d changes of color in 1 s after the change of size", o.changes)
		}
	}
}

// TestCursor holds that the pointer is not in the frames when it is not
// asked for, and says whether it is when it is: a machine without a
// mouse shows none.
func TestCursor(t *testing.T) {
	w := show(t)
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	d := displays[0]
	px, py := w.X+w.Width/2, w.Y+w.Height/2
	if ok, _, err := procSetCursorPos.Call(uintptr(px), uintptr(py)); ok == 0 {
		t.Fatalf("SetCursorPos: %v", err)
	}
	foreign := func(cursor bool) int {
		s, err := Open(Options{Display: d.ID, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		most := 0
		for start := time.Now(); time.Since(start) < 1500*time.Millisecond; {
			f := read(t, s)
			corner := colorAt(f, w.X-d.X+12, w.Y-d.Y+12)
			n := 0
			for y := py - d.Y - 4; y < py-d.Y+28; y++ {
				for x := px - d.X - 4; x < px-d.X+24; x++ {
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
		t.Log("no pointer in the frames that were to have it: this machine may show none")
	}
}

func TestKeepAndClose(t *testing.T) {
	show(t)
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
	for _, f := range kept {
		_ = f.Planes[0].Data[len(f.Planes[0].Data)-1]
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
}

// TestWindowGone holds that a capture ends with an error when its
// window is closed.
func TestWindowGone(t *testing.T) {
	w := show(t)
	s, err := Open(Options{Window: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	read(t, s).Release()
	procPostMessage.Call(w.ID, 0x0010, 0, 0)
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for {
		f, err := s.ReadFrame(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ggvd.ErrClosed) {
				t.Errorf("after the window closed: %v", err)
			} else {
				t.Log(err)
			}
			return
		}
		f.Release()
	}
}

func TestOpenNothing(t *testing.T) {
	if err := load(); err != nil {
		t.Skipf("no capture here: %v", err)
	}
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
