// Package openh264 encodes and decodes H.264 on the processor with
// OpenH264, the codec Cisco publishes for calls, loaded at run time.
//
// The encoder is made for real time: one packet for each frame, no
// pictures out of order, a bitrate that follows SetBitrate. It writes the
// Constrained Baseline profile, which everything decodes, or High. The
// decoder reads those and Main.
//
// The library is libopenh264, version 1.8 or later, as systems package it
// or as Cisco builds it. Nothing of it is in this module: an application
// has its users install it, or ships it.
package openh264

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// EnvLibrary names an environment variable that holds the path of the
// library to load, before the names it is looked for under.
const EnvLibrary = "GGVD_OPENH264_LIBRARY"

// lib is the library, once loaded: a process loads one and keeps it.
type lib struct {
	path                string
	major, minor, patch uint32
	// layerSize is the size of an SLayerBSInfo, which grew in 2.6.
	layerSize uintptr
	// flush says that a decoder has FlushFrame, which came with 2.1.
	flush bool
	// late says that FlushFrame is not to be called after each frame:
	// versions 2.4 run out of pictures at the fourth. Their pictures of
	// High profile come one frame late instead.
	late bool

	createEncoder, destroyEncoder uintptr
	createDecoder, destroyDecoder uintptr
}

var (
	mu     sync.Mutex
	loaded *lib
)

// names are the file names the library is looked for under.
func names() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"openh264.dll", "openh264-8.dll", "openh264-7.dll", "libopenh264.dll"}
	case "darwin":
		return []string{
			"libopenh264.dylib", "libopenh264.8.dylib", "libopenh264.7.dylib",
			"/opt/homebrew/lib/libopenh264.dylib", "/usr/local/lib/libopenh264.dylib",
		}
	}
	return []string{"libopenh264.so.8", "libopenh264.so.7", "libopenh264.so.6", "libopenh264.so.5", "libopenh264.so.4", "libopenh264.so"}
}

// load loads the library at path, or finds it when path is empty.
func load(path string) (*lib, error) {
	mu.Lock()
	defer mu.Unlock()
	if loaded != nil {
		if path != "" && path != loaded.path {
			return nil, fmt.Errorf("openh264: %s is loaded already", loaded.path)
		}
		return loaded, nil
	}
	candidates := []string{path}
	if path == "" {
		candidates = append([]string{os.Getenv(EnvLibrary)}, names()...)
	}
	handle, err := dl.Open(candidates...)
	if err != nil {
		return nil, fmt.Errorf("openh264: %w", err)
	}
	l := &lib{path: handle.Path}
	var version uintptr
	err = handle.Syms(
		"WelsCreateSVCEncoder", &l.createEncoder,
		"WelsDestroySVCEncoder", &l.destroyEncoder,
		"WelsCreateDecoder", &l.createDecoder,
		"WelsDestroyDecoder", &l.destroyDecoder,
		"WelsGetCodecVersionEx", &version,
	)
	if err != nil {
		handle.Close()
		return nil, fmt.Errorf("openh264: %w", err)
	}
	var v [4]uint32
	dl.Call(version, uintptr(unsafe.Pointer(&v)))
	l.major, l.minor, l.patch = v[0], v[1], v[2]
	switch {
	case l.major < 1 || l.major == 1 && l.minor < 8:
		handle.Close()
		return nil, fmt.Errorf("openh264: %w: %s is version %d.%d.%d, and 1.8 or later is needed", ggvd.ErrUnavailable, l.path, l.major, l.minor, l.patch)
	case l.major > 2 || l.major == 2 && l.minor >= 6:
		l.layerSize = layerSize26
	default:
		l.layerSize = layerSize18
	}
	l.flush = l.major > 2 || l.major == 2 && l.minor >= 1
	l.late = l.major == 2 && l.minor == 4
	loaded = l
	return l, nil
}

// Version is the version of the library, as "2.7.0", and where it was
// loaded from. It loads the library if it is not loaded yet.
func Version() (version, path string, err error) {
	l, err := load("")
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%d.%d.%d", l.major, l.minor, l.patch), l.path, nil
}

// method calls a method of an encoder or decoder object: a pointer to a
// pointer to a table of functions that take the object first.
//
//go:uintptrescapes
func method(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	table := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(table, index*int(unsafe.Sizeof(uintptr(0)))))
	all := make([]uintptr, 0, 8)
	all = append(all, uintptr(obj))
	all = append(all, args...)
	return dl.Call(fn, all...)
}

func put32(b []byte, off int, v int32)        { *(*int32)(unsafe.Pointer(&b[off])) = v }
func get32(b []byte, off int) int32           { return *(*int32)(unsafe.Pointer(&b[off])) }
func putF32(b []byte, off int, v float32)     { *(*float32)(unsafe.Pointer(&b[off])) = v }
func putPtr(b []byte, off int, p *byte)       { *(**byte)(unsafe.Pointer(&b[off])) = p }
func getPtr(b []byte, off int) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&b[off])) }
func putBool(b []byte, off int, v bool) {
	b[off] = 0
	if v {
		b[off] = 1
	}
}
