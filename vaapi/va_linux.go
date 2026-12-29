//go:build linux

package vaapi

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// va is libva and libva-drm, once loaded.
type va struct {
	getDisplayDRM, initialize, terminate, errorStr uintptr
	setInfoCallback, setErrorCallback              uintptr
	maxNumEntrypoints, queryConfigEntrypoints      uintptr
	getConfigAttributes, createConfig              uintptr
	destroyConfig                                  uintptr
	createSurfaces, destroySurfaces                uintptr
	createContext, destroyContext                  uintptr
	createBuffer, destroyBuffer                    uintptr
	mapBuffer, unmapBuffer                         uintptr
	beginPicture, renderPicture, endPicture        uintptr
	syncSurface, deriveImage, destroyImage         uintptr
	exportSurfaceHandle                            uintptr
}

var (
	loadOnce sync.Once
	loaded   *va
	loadErr  error
)

func load() (*va, error) {
	loadOnce.Do(func() {
		lib, err := dl.Open("libva.so.2")
		if err != nil {
			loadErr = fmt.Errorf("vaapi: %w", err)
			return
		}
		drm, err := dl.Open("libva-drm.so.2")
		if err != nil {
			loadErr = fmt.Errorf("vaapi: %w", err)
			return
		}
		v := &va{}
		err = lib.Syms(
			"vaInitialize", &v.initialize,
			"vaTerminate", &v.terminate,
			"vaErrorStr", &v.errorStr,
			"vaSetInfoCallback", &v.setInfoCallback,
			"vaSetErrorCallback", &v.setErrorCallback,
			"vaMaxNumEntrypoints", &v.maxNumEntrypoints,
			"vaQueryConfigEntrypoints", &v.queryConfigEntrypoints,
			"vaGetConfigAttributes", &v.getConfigAttributes,
			"vaCreateConfig", &v.createConfig,
			"vaDestroyConfig", &v.destroyConfig,
			"vaCreateSurfaces", &v.createSurfaces,
			"vaDestroySurfaces", &v.destroySurfaces,
			"vaCreateContext", &v.createContext,
			"vaDestroyContext", &v.destroyContext,
			"vaCreateBuffer", &v.createBuffer,
			"vaDestroyBuffer", &v.destroyBuffer,
			"vaMapBuffer", &v.mapBuffer,
			"vaUnmapBuffer", &v.unmapBuffer,
			"vaBeginPicture", &v.beginPicture,
			"vaRenderPicture", &v.renderPicture,
			"vaEndPicture", &v.endPicture,
			"vaSyncSurface", &v.syncSurface,
			"vaDeriveImage", &v.deriveImage,
			"vaDestroyImage", &v.destroyImage,
			"vaExportSurfaceHandle", &v.exportSurfaceHandle,
		)
		if err == nil {
			err = drm.Syms("vaGetDisplayDRM", &v.getDisplayDRM)
		}
		if err != nil {
			loadErr = fmt.Errorf("vaapi: %w", err)
			return
		}
		loaded = v
	})
	return loaded, loadErr
}

// display is a device opened for VA-API.
type display struct {
	va   *va
	file *os.File
	dpy  unsafe.Pointer
}

// check turns a status of the library into an error.
func (d *display) check(what string, status uintptr) error {
	if int32(status) == 0 {
		return nil
	}
	text := ""
	if p := dl.Call(d.va.errorStr, uintptr(int32(status))); p != 0 {
		text = cString(*(*unsafe.Pointer)(unsafe.Pointer(&p)))
	}
	return fmt.Errorf("vaapi: %s: %s (%d)", what, text, int32(status))
}

func cString(p unsafe.Pointer) string {
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

// openDisplay opens a render node for VA-API.
func openDisplay(v *va, path string) (*display, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("vaapi: %w: %w", ggvd.ErrUnavailable, err)
	}
	r := dl.Call(v.getDisplayDRM, file.Fd())
	if r == 0 {
		file.Close()
		return nil, fmt.Errorf("vaapi: %w: %s is no VA-API display", ggvd.ErrUnavailable, path)
	}
	d := &display{va: v, file: file, dpy: *(*unsafe.Pointer)(unsafe.Pointer(&r))}
	// The library writes what it does to the standard error otherwise.
	dl.Call(v.setInfoCallback, uintptr(d.dpy), 0, 0)
	dl.Call(v.setErrorCallback, uintptr(d.dpy), 0, 0)
	var major, minor int32
	if err := d.check("vaInitialize", dl.Call(v.initialize, uintptr(d.dpy), uintptr(unsafe.Pointer(&major)), uintptr(unsafe.Pointer(&minor)))); err != nil {
		file.Close()
		return nil, fmt.Errorf("%w: %w: no driver for %s", ggvd.ErrUnavailable, err, path)
	}
	return d, nil
}

func (d *display) close() {
	dl.Call(d.va.terminate, uintptr(d.dpy))
	d.file.Close()
}

// renderNodes are the devices to try, in order.
func renderNodes(device string) []string {
	if device != "" {
		return []string{device}
	}
	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	sort.Strings(nodes)
	return nodes
}

// Constants of va.h.
const (
	profileH264Main                = 6
	profileH264High                = 7
	profileH264ConstrainedBaseline = 13

	entrypointEncSlice   = 6
	entrypointEncSliceLP = 8

	attribRTFormat         = 0
	attribRateControl      = 5
	attribEncPackedHeaders = 10

	attribNotSupported = 0x80000000
	rtFormatYUV420     = 1
	rcCBR              = 2
	rcVBR              = 4
	rcCQP              = 16
	packedSequence     = 1
	packedPicture      = 2
	progressive        = 1
	invalidID          = 0xffffffff

	bufCoded          = 21
	bufSequence       = 22
	bufPicture        = 23
	bufSlice          = 24
	bufPackedParam    = 25
	bufPackedData     = 26
	bufMisc           = 27
	miscFrameRate     = 0
	miscRateControl   = 1
	miscHRD           = 5
	packedTypeSeq     = 1
	packedTypePic     = 2
	pictureInvalid    = 1
	pictureShortTerm  = 8
	fourccNV12        = 0x3231564e
	surfacePixelFmt   = 1
	surfaceSettable   = 2
	genericTypeInt    = 1
	codedStatusErrors = 0x8000
)
