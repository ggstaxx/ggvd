// Package vpx decodes VP8 and VP9, the codecs of WebM files, on the
// processor with libvpx, loaded at run time.
//
// The library is libvpx 1.6 or later, as systems package it. Nothing of it
// is in this module: an application has its users install it, or ships it.
package vpx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// EnvLibrary names an environment variable that holds the path of the
// library to load, before the names it is looked for under.
const EnvLibrary = "GGVD_VPX_LIBRARY"

// lib is the library, once loaded: a process loads one and keeps it.
type lib struct {
	path                                    string
	init, decode, next, destroy, text, more uintptr
	vp8, vp9                                uintptr
}

var (
	mu     sync.Mutex
	loaded *lib
)

// names are the file names the library is looked for under.
func names() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"vpx.dll", "libvpx.dll", "libvpx-1.dll"}
	case "darwin":
		return []string{"libvpx.dylib", "/opt/homebrew/lib/libvpx.dylib", "/usr/local/lib/libvpx.dylib"}
	}
	out := make([]string, 0, 11)
	for v := 13; v >= 4; v-- {
		out = append(out, fmt.Sprintf("libvpx.so.%d", v))
	}
	return append(out, "libvpx.so")
}

func load(path string) (*lib, error) {
	mu.Lock()
	defer mu.Unlock()
	if loaded != nil {
		if path != "" && path != loaded.path {
			return nil, fmt.Errorf("vpx: %s is loaded already", loaded.path)
		}
		return loaded, nil
	}
	candidates := []string{path}
	if path == "" {
		candidates = append([]string{os.Getenv(EnvLibrary)}, names()...)
	}
	handle, err := dl.Open(candidates...)
	if err != nil {
		return nil, fmt.Errorf("vpx: %w", err)
	}
	l := &lib{path: handle.Path}
	if err := handle.Syms(
		"vpx_codec_dec_init_ver", &l.init,
		"vpx_codec_decode", &l.decode,
		"vpx_codec_get_frame", &l.next,
		"vpx_codec_destroy", &l.destroy,
		"vpx_codec_err_to_string", &l.text,
		"vpx_codec_error_detail", &l.more,
		"vpx_codec_vp8_dx", &l.vp8,
		"vpx_codec_vp9_dx", &l.vp9,
	); err != nil {
		handle.Close()
		return nil, fmt.Errorf("vpx: %w", err)
	}
	loaded = l
	return l, nil
}

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// Library is the path of the library to load, or "" to look for it
	// where EnvLibrary says and where the system has its libraries.
	Library string
	// Threads is how many threads the decoder may use, or 0 for as many as
	// there are processors, up to 4. Only VP9 makes use of them.
	Threads int
}

// What is asked of the library and what it gives, by where it is in the
// structures of vpx_codec.h and vpx_image.h on a system with 64-bit
// pointers.
const (
	// contextSize is more than a vpx_codec_ctx_t has, which is 56.
	contextSize = 256

	errMismatch = 3 // VPX_CODEC_ABI_MISMATCH
	errCorrupt  = 7 // VPX_CODEC_CORRUPT_FRAME

	imFormat  = 0
	imSpace   = 4
	imRange   = 8
	imDepth   = 20
	imWidth   = 24
	imHeight  = 28
	imXShift  = 40
	imYShift  = 44
	imPlanes  = 48
	imStrides = 80
	imageSize = 96
	highDepth = 0x800
	planarYUV = 0x100
	flipped   = 0x200

	spaceUnknown  = 0
	spaceBT601    = 1
	spaceSMPTE170 = 3
)

// versions are the numbers vpx_codec_dec_init_ver is called with: it takes
// only its own, and the structures above are the same for these.
var versions = []uintptr{12, 11}

// Decoder is a decoder of VP8 or VP9. It implements ggvd.Decoder. The
// frames it lends are I420 in CPU memory: pictures with more colors, or
// with more than 8 bits a sample, are brought down to that.
type Decoder struct {
	lib    *lib
	ctx    []byte
	pool   ggvd.Pool
	closed bool
	wait   bool // for a key frame
}

var _ ggvd.Decoder = (*Decoder)(nil)

// NewDecoder makes a decoder for VP8 or VP9. The error wraps
// ggvd.ErrUnavailable when the library is not there.
func NewDecoder(codec ggvd.Codec, o DecoderOptions) (*Decoder, error) {
	if codec != ggvd.VP8 && codec != ggvd.VP9 {
		return nil, fmt.Errorf("vpx: %w: no decoder for %v", ggvd.ErrUnavailable, codec)
	}
	l, err := load(o.Library)
	if err != nil {
		return nil, err
	}
	iface := l.vp8
	if codec == ggvd.VP9 {
		iface = l.vp9
	}
	threads := o.Threads
	if threads <= 0 {
		threads = min(runtime.NumCPU(), 4)
	}
	cfg := make([]byte, 12)
	binary.NativeEndian.PutUint32(cfg, uint32(threads))
	d := &Decoder{lib: l, ctx: make([]byte, contextSize), wait: true}
	var code int32
	for _, version := range versions {
		clear(d.ctx)
		code = int32(dl.Call(l.init, d.context(), dl.Call(iface), uintptr(unsafe.Pointer(&cfg[0])), 0, version))
		if code != errMismatch {
			break
		}
	}
	runtime.KeepAlive(cfg)
	if code != 0 {
		return nil, fmt.Errorf("vpx: %w: the decoder does not start: %s", ggvd.ErrUnavailable, l.say(code))
	}
	// The context points to the configuration no more once it has started,
	// as the library copies it.
	runtime.SetFinalizer(d, func(d *Decoder) { d.Close() })
	return d, nil
}

func (d *Decoder) context() uintptr { return uintptr(unsafe.Pointer(&d.ctx[0])) }

// say is what the library calls an error.
func (l *lib) say(code int32) string { return text(dl.Call(l.text, uintptr(code))) }

// text is a string of C's.
func text(at uintptr) string {
	if at == 0 {
		return ""
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&at))
	n := 0
	for n < 256 && *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

// Decode decodes a packet. See ggvd.Decoder.
func (d *Decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	if len(packet.Data) == 0 {
		return nil, nil
	}
	if d.wait && !packet.Key {
		return nil, fmt.Errorf("vpx: %w", ggvd.ErrKeyFrameNeeded)
	}
	code := int32(dl.Call(d.lib.decode, d.context(), uintptr(unsafe.Pointer(&packet.Data[0])), uintptr(len(packet.Data)), 0, 0))
	runtime.KeepAlive(d)
	if code != 0 {
		d.wait = true
		why := d.lib.say(code)
		if more := text(dl.Call(d.lib.more, d.context())); more != "" {
			why += ": " + more
		}
		return nil, fmt.Errorf("vpx: %w: %s", ggvd.ErrKeyFrameNeeded, why)
	}
	d.wait = false
	// A packet has one picture that is shown, at most. The last is taken
	// should there be more.
	var iter uintptr
	var image unsafe.Pointer
	for {
		at := dl.Call(d.lib.next, d.context(), uintptr(unsafe.Pointer(&iter)))
		if at == 0 {
			break
		}
		image = *(*unsafe.Pointer)(unsafe.Pointer(&at))
	}
	if image == nil {
		return nil, nil
	}
	return d.frame(unsafe.Slice((*byte)(image), imageSize), packet.PTS)
}

// frame copies a picture of the library's.
func (d *Decoder) frame(im []byte, pts time.Duration) (*ggvd.Frame, error) {
	u32 := func(at int) int { return int(binary.NativeEndian.Uint32(im[at:])) }
	format, w, h := u32(imFormat), u32(imWidth), u32(imHeight)
	xs, ys := u32(imXShift), u32(imYShift)
	if format&planarYUV == 0 || w <= 0 || h <= 0 || xs > 1 || ys > 1 {
		return nil, fmt.Errorf("vpx: %w: a picture of %dx%d in format %#x", ggvd.ErrUnsupported, w, h, format)
	}
	f := d.pool.Get(ggvd.FormatI420, w, h)
	f.PTS = pts
	switch u32(imSpace) {
	case spaceBT601, spaceSMPTE170:
		f.Color.Matrix = ggvd.MatrixBT601
	case spaceUnknown:
		// As browsers take it: that of the size.
		if h < 720 {
			f.Color.Matrix = ggvd.MatrixBT601
		}
	}
	f.Color.FullRange = u32(imRange) == 1
	order := [3]int{0, 1, 2}
	if format&flipped != 0 {
		order = [3]int{0, 2, 1}
	}
	shift := 0
	if format&highDepth != 0 {
		shift = max(u32(imDepth)-8, 0)
	}
	for i, p := range order {
		src := *(*unsafe.Pointer)(unsafe.Pointer(&im[imPlanes+8*p]))
		stride := int(int32(u32(imStrides + 4*p)))
		pw, ph, sx, sy := w, h, 1, 1
		if i > 0 {
			pw, ph = (w+1)/2, (h+1)/2
			sx, sy = 2>>xs, 2>>ys
		}
		for y := range ph {
			line := unsafe.Add(src, y*sy*stride)
			to := f.Planes[i].Data[y*f.Planes[i].Stride:][:pw]
			// The last sample of a row that is skipped through may be one
			// further than the picture is wide.
			last := (pw-1)*sx + 1
			switch {
			case format&highDepth != 0:
				from := unsafe.Slice((*uint16)(line), last)
				for x := range to {
					to[x] = byte(from[x*sx] >> shift)
				}
			case sx == 1:
				copy(to, unsafe.Slice((*byte)(line), pw))
			default:
				from := unsafe.Slice((*byte)(line), last)
				for x := range to {
					to[x] = from[x*sx]
				}
			}
		}
	}
	return f, nil
}

// Close frees the decoder.
func (d *Decoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	runtime.SetFinalizer(d, nil)
	if code := int32(dl.Call(d.lib.destroy, d.context())); code != 0 {
		return errors.New("vpx: " + d.lib.say(code))
	}
	return nil
}
