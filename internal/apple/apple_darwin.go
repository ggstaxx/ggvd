// Package apple is what the packages for macOS share: the frameworks of
// the system, loaded at run time and called without cgo.
package apple

import (
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/ggstaxx/ggvd"
)

// Time is a CMTime: a count of units, and how many of them make a second.
type Time struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

// timeValid is kCMTimeFlags_Valid.
const timeValid = 1

// MakeTime is the time of value units of which timescale make a second.
func MakeTime(value int64, timescale int32) Time {
	return Time{Value: value, Timescale: timescale, Flags: timeValid}
}

// Duration is the time as Go counts it, and whether it is a time at
// all.
func (t Time) Duration() (time.Duration, bool) {
	if t.Flags&timeValid == 0 || t.Timescale <= 0 {
		return 0, false
	}
	seconds := t.Value / int64(t.Timescale)
	rest := t.Value % int64(t.Timescale)
	return time.Duration(seconds)*time.Second + time.Duration(rest*int64(time.Second)/int64(t.Timescale)), true
}

// Rect is a CGRect: an origin and a size, four numbers in a row.
type Rect struct{ X, Y, Width, Height float64 }

// The pixel formats of Core Video that this module uses, as their
// four-character codes.
const (
	PixelFormatBGRA     = 0x42475241 // 'BGRA'
	PixelFormatNV12     = 0x34323076 // '420v': video range
	PixelFormatNV12Full = 0x34323066 // '420f'
)

// LockReadOnly is kCVPixelBufferLock_ReadOnly.
const LockReadOnly = 1

// Functions of the frameworks. They are set by Load.
var (
	CFRetain               func(object uintptr) uintptr
	CFRelease              func(object uintptr)
	CFArrayGetCount        func(array uintptr) int
	CFArrayGetValueAtIndex func(array uintptr, index int) uintptr
	CFDictionaryGetValue   func(dict, key uintptr) uintptr
	CFNumberGetValue       func(number uintptr, kind int, out unsafe.Pointer) bool
	CFBooleanGetValue      func(boolean uintptr) bool
	CFDataGetLength        func(data uintptr) int
	CFDataGetBytePtr       func(data uintptr) unsafe.Pointer

	CVPixelBufferLockBaseAddress       func(buffer uintptr, flags uint64) int32
	CVPixelBufferUnlockBaseAddress     func(buffer uintptr, flags uint64) int32
	CVPixelBufferGetBaseAddress        func(buffer uintptr) unsafe.Pointer
	CVPixelBufferGetBytesPerRow        func(buffer uintptr) int
	CVPixelBufferGetWidth              func(buffer uintptr) int
	CVPixelBufferGetHeight             func(buffer uintptr) int
	CVPixelBufferGetPixelFormatType    func(buffer uintptr) uint32
	CVPixelBufferGetPlaneCount         func(buffer uintptr) int
	CVPixelBufferGetBaseAddressOfPlane func(buffer uintptr, plane int) unsafe.Pointer
	CVPixelBufferGetBytesPerRowOfPlane func(buffer uintptr, plane int) int
	CVPixelBufferGetHeightOfPlane      func(buffer uintptr, plane int) int
	CVPixelBufferGetIOSurface          func(buffer uintptr) uintptr
	CVPixelBufferCreate                func(allocator uintptr, width, height int, format uint32, attrs uintptr, out *uintptr) int32

	CMSampleBufferGetImageBuffer            func(sample uintptr) uintptr
	CMSampleBufferGetPresentationTimeStamp  func(sample uintptr) Time
	CMSampleBufferGetSampleAttachmentsArray func(sample uintptr, create bool) uintptr
	CMSampleBufferGetDataBuffer             func(sample uintptr) uintptr
	CMSampleBufferGetFormatDescription      func(sample uintptr) uintptr
	CMSampleBufferDataIsReady               func(sample uintptr) bool

	CGRectMakeWithDictionaryRepresentation func(dict uintptr, rect *Rect) bool
	CGPreflightScreenCaptureAccess         func() bool
	CGRequestScreenCaptureAccess           func() bool
	CGMainDisplayID                        func() uint32
	CGDisplayCopyDisplayMode               func(display uint32) uintptr
	CGDisplayModeGetPixelWidth             func(mode uintptr) int
	CGDisplayModeGetPixelHeight            func(mode uintptr) int
	CGDisplayModeRelease                   func(mode uintptr)

	DispatchQueueCreate func(label *byte, attr uintptr) uintptr
	DispatchRelease     func(object uintptr)

	poolPush func() uintptr
	poolPop  func(pool uintptr)
)

// Handles of the frameworks, for the symbols a package looks up itself.
var (
	CoreFoundation, CoreMedia, CoreVideo, CoreGraphics uintptr
	System                                             uintptr
)

var (
	loadOnce sync.Once
	loadErr  error
)

// Framework loads a framework of the system by its name.
func Framework(name string) (uintptr, error) {
	h, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	return h, nil
}

// Register sets fn, a pointer to a function variable, to the function
// of the library with the name. A symbol that is missing is an error
// instead of a panic.
func Register(fn any, lib uintptr, name string) error {
	addr, err := purego.Dlsym(lib, name)
	if err != nil || addr == 0 {
		return fmt.Errorf("%w: no %s in the system", ggvd.ErrUnavailable, name)
	}
	purego.RegisterFunc(fn, addr)
	return nil
}

// Constant is the object that a global of a framework points to, such
// as a string that is a key.
func Constant(lib uintptr, name string) (uintptr, error) {
	addr, err := purego.Dlsym(lib, name)
	if err != nil || addr == 0 {
		return 0, fmt.Errorf("%w: no %s in the system", ggvd.ErrUnavailable, name)
	}
	return **(**uintptr)(unsafe.Pointer(&addr)), nil
}

// Load loads the frameworks that every package for macOS needs. The
// error wraps ggvd.ErrUnavailable.
func Load() error {
	loadOnce.Do(func() { loadErr = load() })
	return loadErr
}

func load() error {
	var err error
	if CoreFoundation, err = Framework("CoreFoundation"); err != nil {
		return err
	}
	if CoreMedia, err = Framework("CoreMedia"); err != nil {
		return err
	}
	if CoreVideo, err = Framework("CoreVideo"); err != nil {
		return err
	}
	if CoreGraphics, err = Framework("CoreGraphics"); err != nil {
		return err
	}
	if System, err = purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
		return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	libobjc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	for _, f := range []struct {
		fn   any
		lib  uintptr
		name string
	}{
		{&CFRetain, CoreFoundation, "CFRetain"},
		{&CFRelease, CoreFoundation, "CFRelease"},
		{&CFArrayGetCount, CoreFoundation, "CFArrayGetCount"},
		{&CFArrayGetValueAtIndex, CoreFoundation, "CFArrayGetValueAtIndex"},
		{&CFDictionaryGetValue, CoreFoundation, "CFDictionaryGetValue"},
		{&CFNumberGetValue, CoreFoundation, "CFNumberGetValue"},
		{&CFBooleanGetValue, CoreFoundation, "CFBooleanGetValue"},
		{&CFDataGetLength, CoreFoundation, "CFDataGetLength"},
		{&CFDataGetBytePtr, CoreFoundation, "CFDataGetBytePtr"},
		{&CVPixelBufferLockBaseAddress, CoreVideo, "CVPixelBufferLockBaseAddress"},
		{&CVPixelBufferUnlockBaseAddress, CoreVideo, "CVPixelBufferUnlockBaseAddress"},
		{&CVPixelBufferGetBaseAddress, CoreVideo, "CVPixelBufferGetBaseAddress"},
		{&CVPixelBufferGetBytesPerRow, CoreVideo, "CVPixelBufferGetBytesPerRow"},
		{&CVPixelBufferGetWidth, CoreVideo, "CVPixelBufferGetWidth"},
		{&CVPixelBufferGetHeight, CoreVideo, "CVPixelBufferGetHeight"},
		{&CVPixelBufferGetPixelFormatType, CoreVideo, "CVPixelBufferGetPixelFormatType"},
		{&CVPixelBufferGetPlaneCount, CoreVideo, "CVPixelBufferGetPlaneCount"},
		{&CVPixelBufferGetBaseAddressOfPlane, CoreVideo, "CVPixelBufferGetBaseAddressOfPlane"},
		{&CVPixelBufferGetBytesPerRowOfPlane, CoreVideo, "CVPixelBufferGetBytesPerRowOfPlane"},
		{&CVPixelBufferGetHeightOfPlane, CoreVideo, "CVPixelBufferGetHeightOfPlane"},
		{&CVPixelBufferGetIOSurface, CoreVideo, "CVPixelBufferGetIOSurface"},
		{&CVPixelBufferCreate, CoreVideo, "CVPixelBufferCreate"},
		{&CMSampleBufferGetImageBuffer, CoreMedia, "CMSampleBufferGetImageBuffer"},
		{&CMSampleBufferGetPresentationTimeStamp, CoreMedia, "CMSampleBufferGetPresentationTimeStamp"},
		{&CMSampleBufferGetSampleAttachmentsArray, CoreMedia, "CMSampleBufferGetSampleAttachmentsArray"},
		{&CMSampleBufferGetDataBuffer, CoreMedia, "CMSampleBufferGetDataBuffer"},
		{&CMSampleBufferGetFormatDescription, CoreMedia, "CMSampleBufferGetFormatDescription"},
		{&CMSampleBufferDataIsReady, CoreMedia, "CMSampleBufferDataIsReady"},
		{&CGRectMakeWithDictionaryRepresentation, CoreGraphics, "CGRectMakeWithDictionaryRepresentation"},
		{&CGPreflightScreenCaptureAccess, CoreGraphics, "CGPreflightScreenCaptureAccess"},
		{&CGRequestScreenCaptureAccess, CoreGraphics, "CGRequestScreenCaptureAccess"},
		{&CGMainDisplayID, CoreGraphics, "CGMainDisplayID"},
		{&CGDisplayCopyDisplayMode, CoreGraphics, "CGDisplayCopyDisplayMode"},
		{&CGDisplayModeGetPixelWidth, CoreGraphics, "CGDisplayModeGetPixelWidth"},
		{&CGDisplayModeGetPixelHeight, CoreGraphics, "CGDisplayModeGetPixelHeight"},
		{&CGDisplayModeRelease, CoreGraphics, "CGDisplayModeRelease"},
		{&DispatchQueueCreate, System, "dispatch_queue_create"},
		{&DispatchRelease, System, "dispatch_release"},
		{&poolPush, libobjc, "objc_autoreleasePoolPush"},
		{&poolPop, libobjc, "objc_autoreleasePoolPop"},
	} {
		if err := Register(f.fn, f.lib, f.name); err != nil {
			return err
		}
	}
	return nil
}

// Pool runs fn with an autorelease pool, on one thread: the objects
// that Objective-C methods hand out for a while are freed when it
// returns.
func Pool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := poolPush()
	defer poolPop(pool)
	fn()
}

// Selectors, each looked up once.
var (
	selMu sync.Mutex
	sels  = map[string]objc.SEL{}
)

// Sel is the selector with the name.
func Sel(name string) objc.SEL {
	selMu.Lock()
	defer selMu.Unlock()
	s, ok := sels[name]
	if !ok {
		s = objc.RegisterName(name)
		sels[name] = s
	}
	return s
}

// GoString is the text of an NSString, or "" for nil.
func GoString(s objc.ID) string {
	if s == 0 {
		return ""
	}
	p := objc.Send[unsafe.Pointer](s, Sel("UTF8String"))
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

// NSString makes an NSString of the text. It is freed with the
// autorelease pool that is in place.
func NSString(text string) objc.ID {
	b := append([]byte(text), 0)
	s := objc.ID(objc.GetClass("NSString")).Send(Sel("stringWithUTF8String:"), unsafe.Pointer(&b[0]))
	runtime.KeepAlive(b)
	return s
}

// Error is an NSError.
type Error struct {
	Domain string
	Code   int
	Text   string
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%s %d)", e.Text, e.Domain, e.Code) }

// NSError reads an NSError, and returns nil for nil.
func NSError(e objc.ID) *Error {
	if e == 0 {
		return nil
	}
	return &Error{
		Domain: GoString(e.Send(Sel("domain"))),
		Code:   objc.Send[int](e, Sel("code")),
		Text:   GoString(e.Send(Sel("localizedDescription"))),
	}
}

// Status is an error for the OSStatus that a C function of the system
// returned, or nil for zero.
func Status(what string, status int32) error {
	if status == 0 {
		return nil
	}
	return fmt.Errorf("%s: status %d", what, status)
}
