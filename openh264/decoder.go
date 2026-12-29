package openh264

import (
	"fmt"
	"runtime"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// Library is the path of the library to load, as in EncoderOptions.
	Library string
}

// Decoder is an OpenH264 decoder. It implements ggvd.Decoder. The frames
// it lends are I420, in CPU memory.
//
// A packet gives its own picture, but for a stream of Main or High
// profile with versions 2.4 of the library: those give the picture of
// the packet before, so the first packet gives none. The time of a frame
// is that of the packet its picture came in.
type Decoder struct {
	lib    *lib
	obj    unsafe.Pointer
	closed bool
	pool   ggvd.Pool
	info   []byte
}

var _ ggvd.Decoder = (*Decoder)(nil)

// NewDecoder makes a decoder. The error wraps ggvd.ErrUnavailable when
// the library is not there.
func NewDecoder(o DecoderOptions) (*Decoder, error) {
	l, err := load(o.Library)
	if err != nil {
		return nil, err
	}
	d := &Decoder{lib: l, info: make([]byte, bufferInfoSize)}
	if r := dl.Call(l.createDecoder, uintptr(unsafe.Pointer(&d.obj))); int32(r) != 0 || d.obj == nil {
		return nil, fmt.Errorf("openh264: WelsCreateDecoder failed with %d", int32(r))
	}
	quiet := int32(0)
	setOption := decSetOption20
	if l.flush {
		setOption = decSetOption21
	}
	method(d.obj, setOption, decOptionTraceLevel, uintptr(unsafe.Pointer(&quiet)))
	p := make([]byte, decParamSize)
	// A picture that lacks what it refers to is an error, and not one to
	// patch over: the caller asks for a key frame.
	put32(p, dpErrorConceal, errorConcealDisable)
	put32(p, dpBitstreamType, 0)
	if r := method(d.obj, decInitialize, uintptr(unsafe.Pointer(&p[0]))); int32(r) != 0 {
		dl.Call(l.destroyDecoder, uintptr(d.obj))
		return nil, fmt.Errorf("openh264: the decoder does not start (%d)", int32(r))
	}
	runtime.SetFinalizer(d, func(d *Decoder) { d.Close() })
	return d, nil
}

// Decode decodes a packet. See ggvd.Decoder.
func (d *Decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	if len(packet.Data) == 0 {
		return nil, nil
	}
	var planes [3]unsafe.Pointer
	clear(d.info)
	// The library carries the time from the packet to its picture,
	// which is not always the picture of this packet.
	*(*int64)(unsafe.Pointer(&d.info[biTimeIn])) = int64(packet.PTS)
	r := method(d.obj, decDecodeFrameNoDelay,
		uintptr(unsafe.Pointer(&packet.Data[0])), uintptr(len(packet.Data)),
		uintptr(unsafe.Pointer(&planes)), uintptr(unsafe.Pointer(&d.info[0])))
	if state := int32(r); state != 0 {
		return nil, fmt.Errorf("openh264: %w (decoding state %#x)", ggvd.ErrKeyFrameNeeded, state)
	}
	if get32(d.info, biStatus) != 1 && d.lib.flush && !d.lib.late {
		// The library holds a picture back when the stream is of a
		// profile that may have pictures out of order. A call has none,
		// so the picture is asked for now.
		clear(d.info)
		method(d.obj, decFlushFrame, uintptr(unsafe.Pointer(&planes)), uintptr(unsafe.Pointer(&d.info[0])))
	}
	if get32(d.info, biStatus) != 1 || planes[0] == nil {
		return nil, nil
	}
	w, h := int(get32(d.info, biWidth)), int(get32(d.info, biHeight))
	ys, cs := int(get32(d.info, biStride)), int(get32(d.info, biStride+4))
	if format := get32(d.info, biFormat); format != formatI420 || w <= 0 || h <= 0 || ys < w || cs < (w+1)/2 {
		return nil, fmt.Errorf("openh264: a picture of %dx%d in format %d", w, h, format)
	}
	f := d.pool.Get(ggvd.FormatI420, w, h)
	f.PTS = time.Duration(*(*int64)(unsafe.Pointer(&d.info[biTimeOut])))
	ch := (h + 1) / 2
	copyRows(f.Planes[0], planes[0], ys, w, h)
	copyRows(f.Planes[1], planes[1], cs, (w+1)/2, ch)
	copyRows(f.Planes[2], planes[2], cs, (w+1)/2, ch)
	return f, nil
}

// copyRows copies rows of a plane the library holds.
func copyRows(dst ggvd.Plane, src unsafe.Pointer, stride, width, rows int) {
	from := unsafe.Slice((*byte)(src), stride*(rows-1)+width)
	for y := range rows {
		copy(dst.Data[y*dst.Stride:][:width], from[y*stride:])
	}
}

// Close frees the decoder.
func (d *Decoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	runtime.SetFinalizer(d, nil)
	method(d.obj, decUninitialize)
	dl.Call(d.lib.destroyDecoder, uintptr(d.obj))
	d.obj = nil
	return nil
}
