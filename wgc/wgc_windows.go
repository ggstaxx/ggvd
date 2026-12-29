//go:build windows && (amd64 || arm64)

package wgc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
)

// guid is a GUID as COM lays it out.
type guid struct {
	a uint32
	b uint16
	c uint16
	d [8]byte
}

// The interfaces that are asked for, by the identifiers that the
// headers of Windows give them.
var (
	iidCaptureItemInterop = guid{0x3628e81b, 0x3cac, 0x4c60, [8]byte{0xb7, 0xf4, 0x23, 0xce, 0x0e, 0x0c, 0x33, 0x56}}
	iidCaptureItem        = guid{0x79c3f95b, 0x31f7, 0x4ec2, [8]byte{0xa4, 0x64, 0x63, 0x2e, 0xf5, 0xd3, 0x07, 0x60}}
	iidFramePoolStatics2  = guid{0x589b103f, 0x6bbc, 0x5df5, [8]byte{0xa9, 0x91, 0x02, 0xe2, 0x8b, 0x3b, 0x66, 0xd5}}
	iidSessionStatics     = guid{0x2224a540, 0x5974, 0x49aa, [8]byte{0xb2, 0x32, 0x08, 0x82, 0x53, 0x6f, 0x4c, 0xb5}}
	iidSession2           = guid{0x2c39ae40, 0x7d2e, 0x5044, [8]byte{0x80, 0x4e, 0x8b, 0x67, 0x99, 0xd4, 0xcf, 0x9e}}
	iidSession3           = guid{0xf2cdd966, 0x22ae, 0x5ea1, [8]byte{0x95, 0x96, 0x3a, 0x28, 0x93, 0x44, 0xc3, 0xbe}}
	iidClosable           = guid{0x30d5a829, 0x7fa4, 0x4026, [8]byte{0x83, 0xbb, 0xd7, 0x5b, 0xae, 0x4e, 0xa9, 0x9b}}
	iidDxgiAccess         = guid{0xa9b3d012, 0x3df2, 0x4ee3, [8]byte{0xb8, 0xd1, 0x86, 0x95, 0xf4, 0x57, 0xd3, 0xc1}}
	iidDirect3DDevice     = guid{0xa37624ab, 0x8d5f, 0x4650, [8]byte{0x9d, 0x3e, 0x9e, 0xae, 0x3d, 0x9b, 0xc6, 0x70}}
	iidDXGIDevice         = guid{0x54ec77fa, 0x1377, 0x44e6, [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c}}
	iidTexture2D          = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	iidMultithread        = guid{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
)

var (
	combase = syscall.NewLazyDLL("combase.dll")
	d3d11   = syscall.NewLazyDLL("d3d11.dll")
	user32  = syscall.NewLazyDLL("user32.dll")
	dwmapi  = syscall.NewLazyDLL("dwmapi.dll")

	procCoIncrementMTAUsage    = combase.NewProc("CoIncrementMTAUsage")
	procRoGetActivationFactory = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateString    = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString    = combase.NewProc("WindowsDeleteString")

	procD3D11CreateDevice      = d3d11.NewProc("D3D11CreateDevice")
	procCreateDirect3D11Device = d3d11.NewProc("CreateDirect3D11DeviceFromDXGIDevice")

	procEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfo           = user32.NewProc("GetMonitorInfoW")
	procMonitorFromPoint         = user32.NewProc("MonitorFromPoint")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procIsWindow                 = user32.NewProc("IsWindow")
	procGetWindowTextLength      = user32.NewProc("GetWindowTextLengthW")
	procGetWindowText            = user32.NewProc("GetWindowTextW")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procDwmGetWindowAttribute    = dwmapi.NewProc("DwmGetWindowAttribute")
)

// failed reports whether an HRESULT is a failure.
func failed(hr uintptr) bool { return int32(hr) < 0 }

// hresult is the error of a call of COM that failed.
func hresult(what string, hr uintptr) error {
	return fmt.Errorf("wgc: %s: %#08x", what, uint32(hr))
}

// call calls function number index of the interface that an object of
// COM is: the object begins with a pointer to the table of them.
func call(object uintptr, index int, args ...uintptr) uintptr {
	p := *(*unsafe.Pointer)(unsafe.Pointer(&object))
	table := *(*unsafe.Pointer)(p)
	fn := *(*uintptr)(unsafe.Add(table, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	all := make([]uintptr, 0, 1+len(args))
	all = append(append(all, object), args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	return r
}

// Every interface begins with these three.
func query(object uintptr, iid *guid) (uintptr, error) {
	var out uintptr
	if hr := call(object, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); failed(hr) || out == 0 {
		return 0, hresult("an object lacks an interface", hr)
	}
	return out, nil
}

func release(object uintptr) {
	if object != 0 {
		call(object, 2)
	}
}

// factory gets the interface of a class of the Windows Runtime that
// makes its objects.
func factory(class string, iid *guid) (uintptr, error) {
	name, err := syscall.UTF16FromString(class)
	if err != nil {
		return 0, err
	}
	var str uintptr
	if hr, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)-1), uintptr(unsafe.Pointer(&str))); failed(hr) {
		return 0, hresult("WindowsCreateString", hr)
	}
	defer procWindowsDeleteString.Call(str)
	var out uintptr
	if hr, _, _ := procRoGetActivationFactory.Call(str, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); failed(hr) || out == 0 {
		return 0, fmt.Errorf("wgc: %w: this Windows has no %s: %#08x", ggvd.ErrUnavailable, class, uint32(hr))
	}
	return out, nil
}

var (
	loadOnce sync.Once
	loadErr  error
)

// load has the process be part of COM, and holds that this Windows
// captures.
func load() error {
	loadOnce.Do(func() {
		for _, p := range []*syscall.LazyProc{procCoIncrementMTAUsage, procRoGetActivationFactory, procWindowsCreateString, procD3D11CreateDevice, procCreateDirect3D11Device} {
			if err := p.Find(); err != nil {
				loadErr = fmt.Errorf("wgc: %w: %v", ggvd.ErrUnavailable, err)
				return
			}
		}
		// Threads that did not say how they use COM share an apartment
		// from here on, whichever thread a goroutine runs on.
		var cookie uintptr
		if hr, _, _ := procCoIncrementMTAUsage.Call(uintptr(unsafe.Pointer(&cookie))); failed(hr) {
			loadErr = fmt.Errorf("wgc: %w: COM: %#08x", ggvd.ErrUnavailable, uint32(hr))
			return
		}
		statics, err := factory("Windows.Graphics.Capture.GraphicsCaptureSession", &iidSessionStatics)
		if err != nil {
			loadErr = err
			return
		}
		defer release(statics)
		var supported uint8
		if hr := call(statics, 6, uintptr(unsafe.Pointer(&supported))); failed(hr) || supported == 0 {
			loadErr = fmt.Errorf("wgc: %w: this Windows does not capture: %#08x", ggvd.ErrUnavailable, uint32(hr))
		}
	})
	return loadErr
}

type rect struct{ left, top, right, bottom int32 }

// monitorInfo is MONITORINFOEXW.
type monitorInfo struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
	device  [32]uint16
}

// Displays lists the screens.
func Displays() ([]Display, error) {
	if err := load(); err != nil {
		return nil, err
	}
	listMu.Lock()
	defer listMu.Unlock()
	listed.displays = nil
	if ok, _, err := procEnumDisplayMonitors.Call(0, 0, eachDisplay(), 0); ok == 0 {
		return nil, fmt.Errorf("wgc: EnumDisplayMonitors: %v", err)
	}
	return listed.displays, nil
}

// A program has room for some two thousand functions that Windows
// calls, and none is ever freed: those that list are made once, and
// write to what listMu guards.
var (
	listMu sync.Mutex
	listed struct {
		displays []Display
		windows  []Window
	}
	displayOnce, windowOnce sync.Once
	displayFn, windowFn     uintptr
)

func eachDisplay() uintptr {
	displayOnce.Do(func() { displayFn = syscall.NewCallback(oneDisplay) })
	return displayFn
}

func eachWindow() uintptr {
	windowOnce.Do(func() { windowFn = syscall.NewCallback(oneWindow) })
	return windowFn
}

func oneDisplay(monitor, dc, r, data uintptr) uintptr {
	out := &listed.displays
	{
		info := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if ok, _, _ := procGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
			*out = append(*out, Display{
				ID:      monitor,
				Name:    syscall.UTF16ToString(info.device[:]),
				X:       int(info.monitor.left),
				Y:       int(info.monitor.top),
				Width:   int(info.monitor.right - info.monitor.left),
				Height:  int(info.monitor.bottom - info.monitor.top),
				Primary: info.flags&1 != 0,
			})
		}
	}
	return 1
}

// Windows lists the windows that are shown and have a title: those a
// person would pick among.
func Windows() ([]Window, error) {
	if err := load(); err != nil {
		return nil, err
	}
	listMu.Lock()
	defer listMu.Unlock()
	listed.windows = nil
	if ok, _, err := procEnumWindows.Call(eachWindow(), 0); ok == 0 {
		return nil, fmt.Errorf("wgc: EnumWindows: %v", err)
	}
	return listed.windows, nil
}

func oneWindow(window, data uintptr) uintptr {
	out := &listed.windows
	{
		if visible, _, _ := procIsWindowVisible.Call(window); visible == 0 {
			return 1
		}
		// A window that Windows keeps hidden, as one on another
		// desktop: DWMWA_CLOAKED is 14.
		var cloaked uint32
		if procDwmGetWindowAttribute.Find() == nil {
			procDwmGetWindowAttribute.Call(window, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
		}
		if cloaked != 0 {
			return 1
		}
		n, _, _ := procGetWindowTextLength.Call(window)
		if n == 0 {
			return 1
		}
		title := make([]uint16, n+1)
		procGetWindowText.Call(window, uintptr(unsafe.Pointer(&title[0])), n+1)
		var r rect
		procGetWindowRect.Call(window, uintptr(unsafe.Pointer(&r)))
		var pid uint32
		procGetWindowThreadProcessId.Call(window, uintptr(unsafe.Pointer(&pid)))
		*out = append(*out, Window{
			ID:     window,
			Title:  syscall.UTF16ToString(title),
			PID:    int(pid),
			X:      int(r.left),
			Y:      int(r.top),
			Width:  int(r.right - r.left),
			Height: int(r.bottom - r.top),
		})
	}
	return 1
}

// textureDesc is D3D11_TEXTURE2D_DESC.
type textureDesc struct {
	width, height, mipLevels, arraySize uint32
	format                              uint32
	sampleCount, sampleQuality          uint32
	usage, bindFlags, cpuAccess, misc   uint32
}

// mapped is D3D11_MAPPED_SUBRESOURCE.
type mapped struct {
	data     unsafe.Pointer
	rowPitch uint32
	depth    uint32
}

// formatBGRA is DXGI_FORMAT_B8G8R8A8_UNORM, and the same number names
// the format for the Windows Runtime.
const formatBGRA = 87

// buffers is how many textures the system fills ahead, and lent how
// many frames can be kept at a time.
const (
	buffers = 2
	lent    = 4
)

// Source is a capture session.
type Source struct {
	o      Options
	window uintptr

	device, context, d3d uintptr
	item, pool, session  uintptr
	width, height        int32

	mu sync.Mutex
	// next is the frame that waits to be read. A newer one takes its
	// place.
	next   *ggvd.Frame
	ready  chan struct{}
	done   chan struct{}
	ended  chan struct{}
	closed bool
	err    error
	// free are textures that the processor reads, to copy frames to,
	// and out how many of them are lent.
	free []uintptr
	out  int
	// gone says that the device is freed: a frame given back after
	// that frees its texture itself.
	gone     bool
	first    int64
	hasFirst bool
	last     time.Duration
}

// size packs a size as the Windows Runtime passes it: a structure of
// two numbers, in one register.
func size(w, h int32) uintptr { return uintptr(uint32(w)) | uintptr(uint32(h))<<32 }

// Open starts a capture.
func Open(o Options) (*Source, error) {
	if err := load(); err != nil {
		return nil, err
	}
	if o.Display != 0 && o.Window != 0 {
		return nil, errors.New("wgc: both a display and a window to capture")
	}
	s := &Source{o: o, window: o.Window, ready: make(chan struct{}, 1), done: make(chan struct{}), ended: make(chan struct{})}
	if err := s.start(); err != nil {
		s.free3D()
		return nil, err
	}
	go s.run()
	return s, nil
}

func (s *Source) start() error {
	// A device of the GPU, or of the processor where there is none:
	// D3D_DRIVER_TYPE_HARDWARE is 1 and D3D_DRIVER_TYPE_WARP 5,
	// D3D11_CREATE_DEVICE_BGRA_SUPPORT 0x20, D3D11_SDK_VERSION 7.
	var hr uintptr
	for _, driver := range []uintptr{1, 5} {
		hr, _, _ = procD3D11CreateDevice.Call(0, driver, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&s.device)), 0, uintptr(unsafe.Pointer(&s.context)))
		if !failed(hr) && s.device != 0 {
			break
		}
	}
	if failed(hr) || s.device == 0 {
		return fmt.Errorf("wgc: %w: no Direct3D 11 device: %#08x", ggvd.ErrUnavailable, uint32(hr))
	}
	// The system fills textures on threads of its own.
	if mt, err := query(s.device, &iidMultithread); err == nil {
		call(mt, 5, 1)
		release(mt)
	}
	dxgi, err := query(s.device, &iidDXGIDevice)
	if err != nil {
		return err
	}
	defer release(dxgi)
	var inspectable uintptr
	if hr, _, _ := procCreateDirect3D11Device.Call(dxgi, uintptr(unsafe.Pointer(&inspectable))); failed(hr) || inspectable == 0 {
		return hresult("CreateDirect3D11DeviceFromDXGIDevice", hr)
	}
	defer release(inspectable)
	if s.d3d, err = query(inspectable, &iidDirect3DDevice); err != nil {
		return err
	}

	interop, err := factory("Windows.Graphics.Capture.GraphicsCaptureItem", &iidCaptureItemInterop)
	if err != nil {
		return err
	}
	defer release(interop)
	if s.window != 0 {
		if ok, _, _ := procIsWindow.Call(s.window); ok == 0 {
			return fmt.Errorf("wgc: no window %#x", s.window)
		}
		// CreateForWindow.
		if hr := call(interop, 3, s.window, uintptr(unsafe.Pointer(&iidCaptureItem)), uintptr(unsafe.Pointer(&s.item))); failed(hr) || s.item == 0 {
			return hresult(fmt.Sprintf("window %#x is not one that Windows captures", s.window), hr)
		}
	} else {
		monitor := s.o.Display
		if monitor == 0 {
			// The display that has the origin: MONITOR_DEFAULTTOPRIMARY
			// is 1.
			monitor, _, _ = procMonitorFromPoint.Call(0, 1)
		} else {
			info := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
			if ok, _, _ := procGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
				return fmt.Errorf("wgc: no display %#x", monitor)
			}
		}
		// CreateForMonitor.
		if hr := call(interop, 4, monitor, uintptr(unsafe.Pointer(&iidCaptureItem)), uintptr(unsafe.Pointer(&s.item))); failed(hr) || s.item == 0 {
			return hresult(fmt.Sprintf("display %#x is not captured", monitor), hr)
		}
	}
	// The size of the item.
	var dims [2]int32
	if hr := call(s.item, 7, uintptr(unsafe.Pointer(&dims))); failed(hr) {
		return hresult("the size of what is captured", hr)
	}
	s.width, s.height = max(dims[0], 1), max(dims[1], 1)

	statics, err := factory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &iidFramePoolStatics2)
	if err != nil {
		return err
	}
	defer release(statics)
	// CreateFreeThreaded: frames are asked for from any thread.
	if hr := call(statics, 6, s.d3d, formatBGRA, buffers, size(s.width, s.height), uintptr(unsafe.Pointer(&s.pool))); failed(hr) || s.pool == 0 {
		return hresult("the textures for the frames", hr)
	}
	// CreateCaptureSession.
	if hr := call(s.pool, 10, s.item, uintptr(unsafe.Pointer(&s.session))); failed(hr) || s.session == 0 {
		return hresult("the session", hr)
	}
	// The pointer, where Windows lets a program choose, and the border.
	if s2, err := query(s.session, &iidSession2); err == nil {
		cursor := uintptr(0)
		if s.o.Cursor {
			cursor = 1
		}
		call(s2, 7, cursor)
		release(s2)
	}
	if !s.o.Border {
		if s3, err := query(s.session, &iidSession3); err == nil {
			call(s3, 7, 0)
			release(s3)
		}
	}
	// StartCapture.
	if hr := call(s.session, 6); failed(hr) {
		return hresult("the capture did not start", hr)
	}
	return nil
}

// run asks for frames until the source is closed. The system has an
// event for a frame that came, which takes an object of COM made here;
// asking every few milliseconds takes none.
func (s *Source) run() {
	defer close(s.ended)
	tick := time.NewTicker(4 * time.Millisecond)
	defer tick.Stop()
	checked := time.Now()
	for {
		select {
		case <-s.done:
			return
		case <-tick.C:
		}
		for {
			// TryGetNextFrame.
			var frame uintptr
			if hr := call(s.pool, 7, uintptr(unsafe.Pointer(&frame))); failed(hr) {
				s.end(hresult("the next frame", hr))
				return
			}
			if frame == 0 {
				break
			}
			err := s.take(frame)
			if c, e := query(frame, &iidClosable); e == nil {
				call(c, 6)
				release(c)
			}
			release(frame)
			if err != nil {
				s.end(err)
				return
			}
		}
		if s.window != 0 && time.Since(checked) > 250*time.Millisecond {
			checked = time.Now()
			if ok, _, _ := procIsWindow.Call(s.window); ok == 0 {
				s.end(errors.New("wgc: the capture ended: its window is gone"))
				return
			}
		}
	}
}

func (s *Source) end(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// staging gives a texture of a size that the processor reads, a free
// one or a new one, or zero when as many as may be are lent.
func (s *Source) staging(width, height uint32) (uintptr, error) {
	s.mu.Lock()
	for len(s.free) > 0 {
		t := s.free[len(s.free)-1]
		s.free = s.free[:len(s.free)-1]
		var d textureDesc
		call(t, 10, uintptr(unsafe.Pointer(&d)))
		if d.width == width && d.height == height {
			s.out++
			s.mu.Unlock()
			return t, nil
		}
		release(t)
	}
	if s.out >= lent {
		s.mu.Unlock()
		return 0, nil
	}
	s.out++
	s.mu.Unlock()
	// D3D11_USAGE_STAGING is 3 and D3D11_CPU_ACCESS_READ 0x20000.
	d := textureDesc{width: width, height: height, mipLevels: 1, arraySize: 1, format: formatBGRA, sampleCount: 1, usage: 3, cpuAccess: 0x20000}
	var t uintptr
	// CreateTexture2D.
	if hr := call(s.device, 5, uintptr(unsafe.Pointer(&d)), 0, uintptr(unsafe.Pointer(&t))); failed(hr) || t == 0 {
		s.mu.Lock()
		s.out--
		s.mu.Unlock()
		return 0, hresult("a texture to read a frame from", hr)
	}
	return t, nil
}

// giveBack takes a texture back from a frame that was released.
func (s *Source) giveBack(t uintptr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out--
	if s.gone {
		release(t)
		return
	}
	// Unmap.
	call(s.context, 15, t, 0)
	s.free = append(s.free, t)
}

// take copies a frame of the system to memory and hands it on.
func (s *Source) take(frame uintptr) error {
	// ContentSize, SystemRelativeTime and Surface.
	var content [2]int32
	var when int64
	var surface uintptr
	call(frame, 8, uintptr(unsafe.Pointer(&content)))
	call(frame, 7, uintptr(unsafe.Pointer(&when)))
	if hr := call(frame, 6, uintptr(unsafe.Pointer(&surface))); failed(hr) || surface == 0 {
		return hresult("the surface of a frame", hr)
	}
	defer release(surface)
	access, err := query(surface, &iidDxgiAccess)
	if err != nil {
		return err
	}
	defer release(access)
	var texture uintptr
	// GetInterface.
	if hr := call(access, 3, uintptr(unsafe.Pointer(&iidTexture2D)), uintptr(unsafe.Pointer(&texture))); failed(hr) || texture == 0 {
		return hresult("the texture of a frame", hr)
	}
	defer release(texture)
	var desc textureDesc
	call(texture, 10, uintptr(unsafe.Pointer(&desc)))

	// What is captured took another size, as a window does: the next
	// textures are to have it. Recreate.
	if content[0] > 0 && content[1] > 0 && (content[0] != s.width || content[1] != s.height) {
		s.width, s.height = content[0], content[1]
		if hr := call(s.pool, 6, s.d3d, formatBGRA, buffers, size(s.width, s.height)); failed(hr) {
			return hresult("textures of the new size", hr)
		}
	}
	// The picture is the part of the texture that the content fills.
	w, h := min(uint32(max(content[0], 1)), desc.width), min(uint32(max(content[1], 1)), desc.height)

	staging, err := s.staging(desc.width, desc.height)
	if err != nil {
		return err
	}
	if staging == 0 {
		// Every frame that may be lent is: this one is left out.
		return nil
	}
	s.mu.Lock()
	// CopyResource, and Map to read: D3D11_MAP_READ is 1.
	call(s.context, 47, staging, texture)
	var m mapped
	hr := call(s.context, 14, staging, 0, 1, 0, uintptr(unsafe.Pointer(&m)))
	s.mu.Unlock()
	if failed(hr) || m.data == nil || m.rowPitch < w*4 {
		s.mu.Lock()
		s.out--
		s.mu.Unlock()
		release(staging)
		return hresult("the memory of a frame", hr)
	}
	f := &ggvd.Frame{Format: ggvd.FormatBGRX, Width: int(w), Height: int(h)}
	stride := int(m.rowPitch)
	f.Planes[0] = ggvd.Plane{Data: unsafe.Slice((*byte)(m.data), stride*(int(h)-1)+int(w)*4), Stride: stride}
	f.OnRelease(func(*ggvd.Frame) { s.giveBack(staging) })

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		f.Release()
		return nil
	}
	// The time of the system, in units of 100 ns.
	if !s.hasFirst {
		s.first, s.hasFirst = when, true
	}
	pts := time.Duration(when-s.first) * 100
	if pts <= s.last && s.last > 0 {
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
	return nil
}

// ReadFrame waits for the next frame. A few frames can be kept at a
// time; while as many are, the frames that come are left out.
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

// free3D frees the objects of the system.
func (s *Source) free3D() {
	if s.session != 0 {
		if c, err := query(s.session, &iidClosable); err == nil {
			call(c, 6)
			release(c)
		}
	}
	if s.pool != 0 {
		if c, err := query(s.pool, &iidClosable); err == nil {
			call(c, 6)
			release(c)
		}
	}
	release(s.session)
	release(s.pool)
	release(s.item)
	s.mu.Lock()
	s.gone = true
	for _, t := range s.free {
		release(t)
	}
	s.free = nil
	s.mu.Unlock()
	release(s.d3d)
	release(s.context)
	release(s.device)
	s.session, s.pool, s.item, s.d3d, s.context, s.device = 0, 0, 0, 0, 0, 0
}

// Close ends the capture. Frames still lent are to be released before
// it: their memory goes with the source.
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
	close(s.done)
	<-s.ended
	old.Release()
	s.free3D()
	return nil
}
