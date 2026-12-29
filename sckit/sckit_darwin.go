//go:build darwin && !ios && (amd64 || arm64)

package sckit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/apple"
)

// What is loaded once: the framework, the keys of what a frame says of
// itself, and the class of the objects that are given the frames.
var (
	loadOnce sync.Once
	loadErr  error

	keyStatus, keyContentRect, keyContentScale, keyScaleFactor uintptr
	colorSpaceSRGB                                             uintptr
	outputClass                                                objc.Class

	// sources are the sessions, by the object that ScreenCaptureKit
	// calls for each.
	sources sync.Map
)

// debug has what the frames say of themselves written to the standard
// error, for finding out how a system behaves.
var debug atomic.Bool

func init() { debug.Store(os.Getenv("GGVD_SCKIT_DEBUG") != "") }

func sel(name string) objc.SEL { return apple.Sel(name) }

func load() error {
	loadOnce.Do(func() {
		loadErr = func() error {
			if err := apple.Load(); err != nil {
				return err
			}
			lib, err := apple.Framework("ScreenCaptureKit")
			if err != nil {
				return err
			}
			if objc.GetClass("SCShareableContent") == 0 || objc.GetClass("SCStream") == 0 {
				return fmt.Errorf("%w: this macOS has no ScreenCaptureKit: it came with 12.3", ggvd.ErrUnavailable)
			}
			for _, k := range []struct {
				at   *uintptr
				lib  uintptr
				name string
			}{
				{&keyStatus, lib, "SCStreamFrameInfoStatus"},
				{&keyContentRect, lib, "SCStreamFrameInfoContentRect"},
				{&keyContentScale, lib, "SCStreamFrameInfoContentScale"},
				{&keyScaleFactor, lib, "SCStreamFrameInfoScaleFactor"},
				{&colorSpaceSRGB, apple.CoreGraphics, "kCGColorSpaceSRGB"},
			} {
				if *k.at, err = apple.Constant(k.lib, k.name); err != nil {
					return err
				}
			}
			var protocols []*objc.Protocol
			for _, name := range []string{"SCStreamOutput", "SCStreamDelegate"} {
				if p := objc.GetProtocol(name); p != nil {
					protocols = append(protocols, p)
				}
			}
			outputClass, err = objc.RegisterClass("GGVDStreamOutput", objc.GetClass("NSObject"), protocols, nil, []objc.MethodDef{
				{Cmd: sel("stream:didOutputSampleBuffer:ofType:"), Fn: func(self objc.ID, _ objc.SEL, stream, sample objc.ID, kind int) {
					if s, ok := sources.Load(self); ok {
						s.(*Source).sample(uintptr(sample), kind)
					}
				}},
				{Cmd: sel("stream:didStopWithError:"), Fn: func(self objc.ID, _ objc.SEL, stream, err objc.ID) {
					if s, ok := sources.Load(self); ok {
						s.(*Source).stoppedWith(convert(apple.NSError(err)))
					}
				}},
			})
			if err != nil {
				return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
			}
			return nil
		}()
	})
	return loadErr
}

// The errors of ScreenCaptureKit that are told apart: SCStreamError.
const (
	errorDomain        = "com.apple.ScreenCaptureKit.SCStreamErrorDomain"
	errorUserDeclined  = -3801
	errorUserStopped   = -3817
	errorNoWindowsLeft = -3815
)

// convert makes an error of ScreenCaptureKit one of this package.
func convert(e *apple.Error) error {
	if e == nil {
		return nil
	}
	if e.Domain == errorDomain && e.Code == errorUserDeclined {
		return fmt.Errorf("%w: %v", ErrPermission, e)
	}
	return fmt.Errorf("sckit: %w", e)
}

// Allowed reports whether the user has allowed this program to record
// the screen. It asks nobody.
func Allowed() bool {
	if load() != nil {
		return false
	}
	return apple.CGPreflightScreenCaptureAccess()
}

// Request has macOS ask the user to allow this program to record the
// screen, if it has not asked for this program before, and reports
// whether it is allowed now. After the user allows it in the settings,
// macOS wants the program started again.
func Request() bool {
	if load() != nil {
		return false
	}
	return apple.CGRequestScreenCaptureAccess()
}

// answer is how long ScreenCaptureKit is waited for.
const answer = 15 * time.Second

// shareable asks for what can be captured. The object is the caller's
// to release.
func shareable() (objc.ID, error) {
	type result struct {
		content objc.ID
		err     error
	}
	got := make(chan result, 1)
	block := objc.NewBlock(func(_ objc.Block, content, err objc.ID) {
		if content != 0 {
			content.Send(sel("retain"))
		}
		got <- result{content, convert(apple.NSError(err))}
	})
	objc.ID(objc.GetClass("SCShareableContent")).Send(sel("getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:"), false, false, block)
	select {
	case r := <-got:
		block.Release()
		if r.err != nil {
			return 0, r.err
		}
		if r.content == 0 {
			return 0, errors.New("sckit: the system named nothing to capture")
		}
		return r.content, nil
	case <-time.After(answer):
		return 0, errors.New("sckit: the system did not say what can be captured")
	}
}

// each calls fn with the objects of an NSArray.
func each(array objc.ID, fn func(objc.ID)) {
	if array == 0 {
		return
	}
	n := objc.Send[int](array, sel("count"))
	for i := range n {
		fn(array.Send(sel("objectAtIndex:"), i))
	}
}

func display(d objc.ID) Display {
	frame := objc.Send[apple.Rect](d, sel("frame"))
	out := Display{
		ID:     objc.Send[uint32](d, sel("displayID")),
		X:      int(math.Round(frame.X)),
		Y:      int(math.Round(frame.Y)),
		Width:  objc.Send[int](d, sel("width")),
		Height: objc.Send[int](d, sel("height")),
	}
	out.PixelWidth, out.PixelHeight = out.Width, out.Height
	if mode := apple.CGDisplayCopyDisplayMode(out.ID); mode != 0 {
		if w, h := apple.CGDisplayModeGetPixelWidth(mode), apple.CGDisplayModeGetPixelHeight(mode); w > 0 && h > 0 {
			out.PixelWidth, out.PixelHeight = w, h
		}
		apple.CGDisplayModeRelease(mode)
	}
	return out
}

func window(w objc.ID) Window {
	frame := objc.Send[apple.Rect](w, sel("frame"))
	out := Window{
		ID:       objc.Send[uint32](w, sel("windowID")),
		Title:    apple.GoString(w.Send(sel("title"))),
		X:        int(math.Round(frame.X)),
		Y:        int(math.Round(frame.Y)),
		Width:    int(math.Round(frame.Width)),
		Height:   int(math.Round(frame.Height)),
		OnScreen: objc.Send[bool](w, sel("isOnScreen")),
		Layer:    objc.Send[int](w, sel("windowLayer")),
	}
	if app := w.Send(sel("owningApplication")); app != 0 {
		out.App = apple.GoString(app.Send(sel("applicationName")))
		out.BundleID = apple.GoString(app.Send(sel("bundleIdentifier")))
		out.PID = int(objc.Send[int32](app, sel("processID")))
	}
	return out
}

// Displays lists the screens.
func Displays() ([]Display, error) {
	if err := load(); err != nil {
		return nil, err
	}
	var out []Display
	var err error
	apple.Pool(func() {
		var content objc.ID
		if content, err = shareable(); err != nil {
			return
		}
		defer content.Send(sel("release"))
		each(content.Send(sel("displays")), func(d objc.ID) { out = append(out, display(d)) })
	})
	return out, err
}

// Windows lists the windows of every program, those that are not shown
// too.
func Windows() ([]Window, error) {
	if err := load(); err != nil {
		return nil, err
	}
	var out []Window
	var err error
	apple.Pool(func() {
		var content objc.ID
		if content, err = shareable(); err != nil {
			return
		}
		defer content.Send(sel("release"))
		each(content.Send(sel("windows")), func(w objc.ID) { out = append(out, window(w)) })
	})
	return out, err
}

// Source is a capture session.
type Source struct {
	o      Options
	window bool
	// scale is the pixels in a point of what is captured.
	scale float64

	stream, output, filter objc.ID
	queue                  uintptr

	mu sync.Mutex
	// next is the frame that waits to be read. A newer one takes its
	// place.
	next *ggvd.Frame
	// ready is told that there is a frame or an end, and done is
	// closed by Close.
	ready  chan struct{}
	done   chan struct{}
	closed bool
	err    error
	// width and height are the size that the stream was last told to
	// make its buffers.
	width, height int
	first         time.Duration
	hasFirst      bool
	last          time.Duration
	logged        int
}

// queueDepth is how many buffers the stream has. The frames that are
// lent and not released are of them, so a few can be kept.
const queueDepth = 6

// Open starts a capture.
func Open(o Options) (*Source, error) {
	if err := load(); err != nil {
		return nil, err
	}
	if o.Display != 0 && o.Window != 0 {
		return nil, errors.New("sckit: both a display and a window to capture")
	}
	s := &Source{o: o, ready: make(chan struct{}, 1), done: make(chan struct{})}
	var err error
	// The frames wait for the start to be over: they take the lock.
	s.mu.Lock()
	apple.Pool(func() { err = s.start() })
	s.mu.Unlock()
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Source) start() error {
	content, err := shareable()
	if err != nil {
		return err
	}
	defer content.Send(sel("release"))

	wantDisplay := s.o.Display
	if s.o.Window == 0 && wantDisplay == 0 {
		wantDisplay = apple.CGMainDisplayID()
	}
	var target, first objc.ID
	var targetInfo, firstInfo Display
	var screens []Display
	each(content.Send(sel("displays")), func(d objc.ID) {
		info := display(d)
		screens = append(screens, info)
		if first == 0 {
			first, firstInfo = d, info
		}
		if s.o.Window == 0 && target == 0 && info.ID == wantDisplay {
			target, targetInfo = d, info
		}
	})
	if s.o.Window == 0 && target == 0 && s.o.Display == 0 && first != 0 {
		target, targetInfo = first, firstInfo
	}
	if s.o.Window == 0 && target != 0 {
		s.width, s.height = targetInfo.PixelWidth, targetInfo.PixelHeight
		s.scale = 1
		if targetInfo.Width > 0 {
			s.scale = float64(targetInfo.PixelWidth) / float64(targetInfo.Width)
		}
	}
	filter := objc.ID(objc.GetClass("SCContentFilter")).Send(sel("alloc"))
	if s.o.Window != 0 {
		s.window = true
		var points apple.Rect
		each(content.Send(sel("windows")), func(w objc.ID) {
			if target == 0 && objc.Send[uint32](w, sel("windowID")) == s.o.Window {
				target = w
				points = objc.Send[apple.Rect](w, sel("frame"))
			}
		})
		if target == 0 {
			return fmt.Errorf("sckit: no window %d", s.o.Window)
		}
		s.filter = filter.Send(sel("initWithDesktopIndependentWindow:"), target)
		// The pixels in a point: the filter knows, from macOS 14, and
		// before that the display holding the window (or the first) is
		// taken for it.
		s.scale = 1
		if objc.Send[bool](s.filter, sel("respondsToSelector:"), sel("pointPixelScale")) {
			if v := objc.Send[float32](s.filter, sel("pointPixelScale")); v > 0 {
				s.scale = float64(v)
			}
		} else if len(screens) > 0 {
			d := screens[0]
			cx, cy := points.X+points.Width/2, points.Y+points.Height/2
			for _, sc := range screens {
				if cx >= float64(sc.X) && cx < float64(sc.X+sc.Width) && cy >= float64(sc.Y) && cy < float64(sc.Y+sc.Height) {
					d = sc
					break
				}
			}
			if d.Width > 0 {
				s.scale = float64(d.PixelWidth) / float64(d.Width)
			}
		}
		s.width = int(math.Round(points.Width * s.scale))
		s.height = int(math.Round(points.Height * s.scale))
	} else {
		if target == 0 {
			if s.o.Display != 0 {
				return fmt.Errorf("sckit: no display %d", s.o.Display)
			}
			return errors.New("sckit: no display")
		}
		empty := objc.ID(objc.GetClass("NSArray")).Send(sel("array"))
		s.filter = filter.Send(sel("initWithDisplay:excludingWindows:"), target, empty)
	}
	if s.filter == 0 {
		return errors.New("sckit: the system made no filter for what is to be captured")
	}
	if s.width <= 0 || s.height <= 0 {
		return fmt.Errorf("sckit: what is to be captured is %dx%d", s.width, s.height)
	}

	s.output = objc.ID(outputClass).Send(sel("new"))
	if s.output == 0 {
		return errors.New("sckit: no object to be given the frames")
	}
	sources.Store(s.output, s)
	config := s.configuration(s.width, s.height)
	defer config.Send(sel("release"))
	s.stream = objc.ID(objc.GetClass("SCStream")).Send(sel("alloc")).Send(sel("initWithFilter:configuration:delegate:"), s.filter, config, s.output)
	if s.stream == 0 {
		return errors.New("sckit: the system made no stream")
	}
	label := []byte("ggvd.sckit\x00")
	s.queue = apple.DispatchQueueCreate(&label[0], 0)
	var nserr objc.ID
	// The type of the output is the screen: 0. Sound is not taken.
	if !objc.Send[bool](s.stream, sel("addStreamOutput:type:sampleHandlerQueue:error:"), s.output, 0, s.queue, unsafe.Pointer(&nserr)) {
		if err := convert(apple.NSError(nserr)); err != nil {
			return err
		}
		return errors.New("sckit: the stream did not take the object for its frames")
	}

	started := make(chan error, 1)
	block := objc.NewBlock(func(_ objc.Block, err objc.ID) { started <- convert(apple.NSError(err)) })
	s.stream.Send(sel("startCaptureWithCompletionHandler:"), block)
	select {
	case err := <-started:
		block.Release()
		return err
	case <-time.After(answer):
		return errors.New("sckit: the capture did not start")
	}
}

// configuration makes the settings of a stream with buffers of a size.
// The caller releases it.
func (s *Source) configuration(width, height int) objc.ID {
	config := objc.ID(objc.GetClass("SCStreamConfiguration")).Send(sel("new"))
	config.Send(sel("setWidth:"), width)
	config.Send(sel("setHeight:"), height)
	config.Send(sel("setPixelFormat:"), uint32(apple.PixelFormatBGRA))
	config.Send(sel("setShowsCursor:"), s.o.Cursor)
	config.Send(sel("setQueueDepth:"), queueDepth)
	// The colors as most pictures have them, whatever the display.
	config.Send(sel("setColorSpaceName:"), objc.ID(colorSpaceSRGB))
	// A window is not made larger than it is to fill a buffer.
	config.Send(sel("setScalesToFit:"), false)
	rate := s.o.FrameRate
	if rate <= 0 {
		rate = 60
	}
	config.Send(sel("setMinimumFrameInterval:"), apple.MakeTime(1, int32(rate)))
	return config
}

// number reads a CFNumber of a dictionary as a float, or gives the
// fallback.
func number(dict, key uintptr, fallback float64) float64 {
	v := apple.CFDictionaryGetValue(dict, key)
	if v == 0 {
		return fallback
	}
	var out float64
	// kCFNumberFloat64Type is 13.
	if !apple.CFNumberGetValue(v, 13, unsafe.Pointer(&out)) && out == 0 {
		return fallback
	}
	return out
}

// The states of a frame that are told apart: SCFrameStatus. A frame
// that is not complete has no new picture.
const frameComplete = 0

// sample is given a buffer of the stream, on the queue of the stream.
func (s *Source) sample(sample uintptr, kind int) {
	if kind != 0 || sample == 0 {
		return
	}
	s.mu.Lock()
	window, points := s.window, s.scale
	s.mu.Unlock()
	attachments := apple.CMSampleBufferGetSampleAttachmentsArray(sample, false)
	if attachments == 0 || apple.CFArrayGetCount(attachments) == 0 {
		return
	}
	info := apple.CFArrayGetValueAtIndex(attachments, 0)
	if info == 0 {
		return
	}
	status := int(number(info, keyStatus, -1))
	buffer := apple.CMSampleBufferGetImageBuffer(sample)
	if debug.Load() && s.logged < 400 {
		s.logged++
		var rect apple.Rect
		has := false
		if d := apple.CFDictionaryGetValue(info, keyContentRect); d != 0 {
			has = apple.CGRectMakeWithDictionaryRepresentation(d, &rect)
		}
		w, h := 0, 0
		if buffer != 0 {
			w, h = apple.CVPixelBufferGetWidth(buffer), apple.CVPixelBufferGetHeight(buffer)
		}
		fmt.Fprintf(os.Stderr, "sckit: status %d, buffer %dx%d, content %v %+v, content scale %v, scale factor %v\n", status, w, h, has, rect, number(info, keyContentScale, -1), number(info, keyScaleFactor, -1))
	}
	if status != frameComplete || buffer == 0 {
		return
	}
	if apple.CVPixelBufferGetPixelFormatType(buffer) != apple.PixelFormatBGRA {
		return
	}
	bw, bh := apple.CVPixelBufferGetWidth(buffer), apple.CVPixelBufferGetHeight(buffer)

	// Where the picture is in the buffer, which matters for a window:
	// its buffer stays as it is while the window changes its size.
	w, h := bw, bh
	if window {
		var rect apple.Rect
		if d := apple.CFDictionaryGetValue(info, keyContentRect); d != 0 && apple.CGRectMakeWithDictionaryRepresentation(d, &rect) {
			factor := number(info, keyScaleFactor, points)
			scale := number(info, keyContentScale, 1)
			if factor <= 0 {
				factor = 1
			}
			if scale <= 0 {
				scale = 1
			}
			cw, ch := int(math.Round(rect.Width*factor)), int(math.Round(rect.Height*factor))
			if cw > 0 && ch > 0 {
				w, h = min(cw, bw), min(ch, bh)
			}
			// The size the window has in pixels, which the buffers
			// are to have.
			s.resize(int(math.Round(rect.Width*factor/scale)), int(math.Round(rect.Height*factor/scale)))
		}
	}

	if apple.CVPixelBufferLockBaseAddress(buffer, apple.LockReadOnly) != 0 {
		return
	}
	base := apple.CVPixelBufferGetBaseAddress(buffer)
	stride := apple.CVPixelBufferGetBytesPerRow(buffer)
	if base == nil || stride < bw*4 {
		apple.CVPixelBufferUnlockBaseAddress(buffer, apple.LockReadOnly)
		return
	}
	apple.CFRetain(buffer)
	f := &ggvd.Frame{Format: ggvd.FormatBGRX, Width: w, Height: h}
	f.Planes[0] = ggvd.Plane{Data: unsafe.Slice((*byte)(base), stride*(h-1)+w*4), Stride: stride}
	if w == bw && h == bh {
		f.CVPixelBuffer = buffer
	}
	f.OnRelease(func(*ggvd.Frame) {
		apple.CVPixelBufferUnlockBaseAddress(buffer, apple.LockReadOnly)
		apple.CFRelease(buffer)
	})

	pts, ok := apple.CMSampleBufferGetPresentationTimeStamp(sample).Duration()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		f.Release()
		return
	}
	if !ok {
		pts = s.first + s.last + time.Millisecond
	}
	if !s.hasFirst {
		s.first, s.hasFirst = pts, true
	}
	if pts -= s.first; pts <= s.last && s.last > 0 {
		pts = s.last + time.Microsecond
	}
	s.last = pts
	f.PTS = pts
	old := s.next
	s.next = f
	s.mu.Unlock()
	old.Release()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// resize has the stream make its buffers the size that a window has
// taken.
func (s *Source) resize(width, height int) {
	if width <= 0 || height <= 0 {
		return
	}
	s.mu.Lock()
	if s.closed || (width == s.width && height == s.height) {
		s.mu.Unlock()
		return
	}
	s.width, s.height = width, height
	s.mu.Unlock()
	config := s.configuration(width, height)
	s.stream.Send(sel("updateConfiguration:completionHandler:"), config, objc.ID(0))
	config.Send(sel("release"))
}

// stoppedWith is told that the stream ended by itself.
func (s *Source) stoppedWith(err error) {
	if err == nil {
		err = errors.New("sckit: the capture ended")
	}
	s.mu.Lock()
	if s.err == nil {
		s.err = fmt.Errorf("sckit: the capture ended: its display or window is gone, or the user stopped it: %w", err)
	}
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// ReadFrame waits for the next frame. The frame is a buffer of the
// system: of the few the stream has, so a frame that is kept is one
// fewer for it to fill.
func (s *Source) ReadFrame(ctx context.Context) (*ggvd.Frame, error) {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ggvd.ErrClosed
		}
		if f := s.next; f != nil {
			s.next = nil
			s.mu.Unlock()
			return f, nil
		}
		err := s.err
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		select {
		case <-s.ready:
		case <-s.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Close ends the capture. A frame that is still lent stays as it is
// until it is released.
func (s *Source) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	old := s.next
	s.next = nil
	s.mu.Unlock()
	old.Release()
	// A read that waits is let go.
	close(s.done)

	apple.Pool(func() {
		if s.stream != 0 {
			stopped := make(chan struct{}, 1)
			block := objc.NewBlock(func(_ objc.Block, err objc.ID) { stopped <- struct{}{} })
			s.stream.Send(sel("stopCaptureWithCompletionHandler:"), block)
			select {
			case <-stopped:
				block.Release()
			case <-time.After(5 * time.Second):
			}
			s.stream.Send(sel("release"))
		}
		if s.output != 0 {
			sources.Delete(s.output)
			s.output.Send(sel("release"))
		}
		if s.filter != 0 {
			s.filter.Send(sel("release"))
		}
		if s.queue != 0 {
			apple.DispatchRelease(s.queue)
		}
	})
	return nil
}
