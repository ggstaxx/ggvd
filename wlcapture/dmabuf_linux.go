//go:build linux

package wlcapture

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
	"github.com/ggstaxx/ggvd/internal/wl"
)

// Buffers in GPU memory are made with libgbm, on the device the
// compositor names, and handed over with zwp_linux_dmabuf_v1. They are
// linear, so that they can be mapped and read here as well.

const (
	linuxDmabuf    = "zwp_linux_dmabuf_v1"
	modifierLinear = 0

	// DMA_BUF_IOCTL_SYNC, and its flags: reading begins, reading ends.
	dmabufSync      = 0x40086200
	dmabufSyncStart = 1
	dmabufSyncEnd   = 1 | 4
)

// The DRM formats that are taken, in the order they are wished for, and
// what their bytes are in memory.
var drmFormats = []struct {
	fourcc uint32
	format ggvd.PixelFormat
}{
	{'X' | 'R'<<8 | '2'<<16 | '4'<<24, ggvd.FormatBGRX},
	{'X' | 'B'<<8 | '2'<<16 | '4'<<24, ggvd.FormatRGBX},
	{'A' | 'R'<<8 | '2'<<16 | '4'<<24, ggvd.FormatBGRA},
	{'A' | 'B'<<8 | '2'<<16 | '4'<<24, ggvd.FormatRGBA},
}

// gbm is libgbm, once loaded.
type gbm struct {
	createDevice, deviceDestroy  uintptr
	boCreateWithModifiers        uintptr
	boDestroy, boGetFD           uintptr
	boGetStride, boGetOffset     uintptr
	boGetModifier, boGetPlaneCnt uintptr
}

var (
	gbmOnce   sync.Once
	gbmLoaded *gbm
	gbmErr    error
)

func loadGBM() (*gbm, error) {
	gbmOnce.Do(func() {
		lib, err := dl.Open("libgbm.so.1")
		if err != nil {
			gbmErr = err
			return
		}
		g := &gbm{}
		gbmErr = lib.Syms(
			"gbm_create_device", &g.createDevice,
			"gbm_device_destroy", &g.deviceDestroy,
			"gbm_bo_create_with_modifiers", &g.boCreateWithModifiers,
			"gbm_bo_destroy", &g.boDestroy,
			"gbm_bo_get_fd", &g.boGetFD,
			"gbm_bo_get_stride", &g.boGetStride,
			"gbm_bo_get_offset", &g.boGetOffset,
			"gbm_bo_get_modifier", &g.boGetModifier,
			"gbm_bo_get_plane_count", &g.boGetPlaneCnt,
		)
		if gbmErr == nil {
			gbmLoaded = g
		}
	})
	return gbmLoaded, gbmErr
}

// allocator makes buffers on one device.
type allocator struct {
	g      *gbm
	fd     int
	device uintptr
}

// newAllocator opens the device with the number the compositor gave.
func newAllocator(rdev uint64) (*allocator, error) {
	g, err := loadGBM()
	if err != nil {
		return nil, err
	}
	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	cards, _ := filepath.Glob("/dev/dri/card*")
	for _, node := range append(nodes, cards...) {
		var st unix.Stat_t
		if unix.Stat(node, &st) != nil || st.Rdev != rdev {
			continue
		}
		fd, err := unix.Open(node, unix.O_RDWR|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, err
		}
		device := dl.Call(g.createDevice, uintptr(fd))
		if device == 0 {
			unix.Close(fd)
			return nil, errors.New("wlcapture: gbm_create_device failed")
		}
		return &allocator{g: g, fd: fd, device: device}, nil
	}
	return nil, fmt.Errorf("wlcapture: no device %d:%d under /dev/dri", unix.Major(rdev), unix.Minor(rdev))
}

func (a *allocator) close() {
	dl.Call(a.g.deviceDestroy, a.device)
	unix.Close(a.fd)
}

// newDMABuffer makes a buffer in GPU memory of the size and format asked
// for, mapped for reading.
func (s *Source) newDMABuffer() (*buffer, error) {
	g := s.alloc.g
	modifier := uint64(modifierLinear)
	bo := dl.Call(g.boCreateWithModifiers, s.alloc.device, uintptr(s.width), uintptr(s.height), uintptr(s.dmaFourCC), uintptr(unsafe.Pointer(&modifier)), 1)
	if bo == 0 {
		return nil, errors.New("wlcapture: gbm_bo_create_with_modifiers failed")
	}
	if n := int32(dl.Call(g.boGetPlaneCnt, bo)); n != 1 || uint64(dl.Call(g.boGetModifier, bo)) != modifierLinear {
		dl.Call(g.boDestroy, bo)
		return nil, errors.New("wlcapture: the device made a buffer that is not linear")
	}
	fd := int(int32(dl.Call(g.boGetFD, bo)))
	if fd < 0 {
		dl.Call(g.boDestroy, bo)
		return nil, errors.New("wlcapture: gbm_bo_get_fd failed")
	}
	stride, offset := int(uint32(dl.Call(g.boGetStride, bo))), int(uint32(dl.Call(g.boGetOffset, bo, 0)))
	size := offset + stride*s.height
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		unix.Close(fd)
		dl.Call(g.boDestroy, bo)
		return nil, fmt.Errorf("wlcapture: mapping a buffer of the GPU: %w", err)
	}
	b := &buffer{id: s.c.NewID(), data: data, width: s.width, height: s.height, format: s.format, bo: bo, fd: fd, stride: stride, offset: offset}
	params := s.c.NewID()
	err = errors.Join(
		s.c.Send(s.dmabuf, 1, params),
		s.c.Send(params, 1, wl.FD(fd), uint32(0), uint32(offset), uint32(stride), uint32(modifier>>32), uint32(modifier)),
		s.c.Send(params, 3, b.id, int32(s.width), int32(s.height), s.dmaFourCC, uint32(0)),
		s.c.Send(params, 0),
	)
	if err != nil {
		unix.Munmap(data)
		unix.Close(fd)
		dl.Call(g.boDestroy, bo)
		return nil, err
	}
	b.dma = &ggvd.DMABuf{FourCC: s.dmaFourCC, Modifier: modifier, Planes: []ggvd.DMABufPlane{{FD: fd, Offset: uint32(offset), Stride: uint32(stride)}}}
	return b, nil
}

// sync tells the kernel that the buffer is about to be read here, or
// that it was.
func (b *buffer) sync(flags uint64) {
	if b.dma != nil {
		unix.Syscall(unix.SYS_IOCTL, uintptr(b.fd), dmabufSync, uintptr(unsafe.Pointer(&flags)))
	}
}
