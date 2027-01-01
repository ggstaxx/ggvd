package openh264

import (
	"fmt"
	"runtime"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// Library is the path of the library to load, as in EncoderOptions.
	Library string
	// Reorder says that the stream may have its pictures in another
	// order than they are shown in, as one with B frames has. Pictures
	// then come some packets late. Without it the decoder finds out at
	// the first B slice, and asks for a key frame to go on from.
	Reorder bool
}

// Decoder is an OpenH264 decoder. It implements ggvd.Decoder. The frames
// it lends are I420, in CPU memory.
//
// A packet gives its own picture, but for a stream of Main or High
// profile with versions 2.4 of the library: those give the picture of
// the packet before, so the first packet gives none. A stream with B
// frames, which a call does not send, has its pictures some packets
// late: see DecoderOptions.Reorder. The time of a frame
// is that of the packet its picture came in.
type Decoder struct {
	lib    *lib
	obj    unsafe.Pointer
	closed bool
	pool   ggvd.Pool
	info   []byte
	// reorder says that the stream has pictures in another order than
	// they are shown in, as a B slice tells: the library is then left
	// to hold pictures back as it does.
	reorder bool
	// asked says that a picture was asked for early since the last key
	// frame, and wait that the stream turned out to be out of order
	// after that: the library has lost its place, and finds it at the
	// next key frame.
	asked, wait bool
}

var _ ggvd.Decoder = (*Decoder)(nil)

// NewDecoder makes a decoder. The error wraps ggvd.ErrUnavailable when
// the library is not there.
func NewDecoder(o DecoderOptions) (*Decoder, error) {
	l, err := load(o.Library)
	if err != nil {
		return nil, err
	}
	d := &Decoder{lib: l, info: make([]byte, bufferInfoSize), reorder: o.Reorder}
	if r := dl.Call(l.createDecoder, uintptr(unsafe.Pointer(&d.obj))); int32(r) != 0 || d.obj == nil {
		return nil, fmt.Errorf("openh264: WelsCreateDecoder failed with %d", int32(r))
	}
	quiet := int32(0)
	setOption := decSetOption20
	if l.flush {
		setOption = decSetOption21
	}
	method(d.obj, setOption, decOptionTraceLevel, uintptr(unsafe.Pointer(&quiet)))
	if err := d.start(); err != nil {
		dl.Call(l.destroyDecoder, uintptr(d.obj))
		return nil, err
	}
	runtime.SetFinalizer(d, func(d *Decoder) { d.Close() })
	return d, nil
}

// start has the library begin a stream.
func (d *Decoder) start() error {
	p := make([]byte, decParamSize)
	// A picture that lacks what it refers to is an error, and not one to
	// patch over: the caller asks for a key frame.
	put32(p, dpErrorConceal, errorConcealDisable)
	put32(p, dpBitstreamType, 0)
	if r := method(d.obj, decInitialize, uintptr(unsafe.Pointer(&p[0]))); int32(r) != 0 {
		return fmt.Errorf("openh264: the decoder does not start (%d)", int32(r))
	}
	return nil
}

// Decode decodes a packet. See ggvd.Decoder.
func (d *Decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	if len(packet.Data) == 0 {
		return nil, nil
	}
	was := d.wait
	if d.order(packet.Data); d.wait {
		if !was {
			// The library begins anew, without the pictures it holds.
			method(d.obj, decUninitialize)
			if err := d.start(); err != nil {
				return nil, err
			}
		}
		return nil, fmt.Errorf("openh264: %w: the stream has pictures out of order", ggvd.ErrKeyFrameNeeded)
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
	if get32(d.info, biStatus) != 1 && d.lib.flush && !d.lib.late && !d.reorder {
		// The library holds a picture back when the stream is of a
		// profile that may have pictures out of order. A call has none,
		// so the picture is asked for now. A stream that does have them
		// is left alone: asking in the middle of one loses the pictures
		// that refer to those not shown yet.
		d.asked = true
		clear(d.info)
		method(d.obj, decFlushFrame, uintptr(unsafe.Pointer(&planes)), uintptr(unsafe.Pointer(&d.info[0])))
	}
	return d.picture(&planes)
}

// picture copies the picture that the library has given, if it has.
func (d *Decoder) picture(planes *[3]unsafe.Pointer) (*ggvd.Frame, error) {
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

var _ ggvd.Flusher = (*Decoder)(nil)

// Flush lends the next of the pictures that the library holds back, after
// the last packet of a stream with pictures out of order. See ggvd.Flusher.
func (d *Decoder) Flush() (*ggvd.Frame, error) {
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	if !d.lib.flush {
		return nil, nil
	}
	end := int32(1)
	method(d.obj, decSetOption21, decOptionEndOfStream, uintptr(unsafe.Pointer(&end)))
	var planes [3]unsafe.Pointer
	clear(d.info)
	method(d.obj, decFlushFrame, uintptr(unsafe.Pointer(&planes)), uintptr(unsafe.Pointer(&d.info[0])))
	f, err := d.picture(&planes)
	if f != nil || err != nil {
		return f, err
	}
	// That was the end. The library begins anew for the next stream, which
	// version 2.6 does not decode after the last one otherwise.
	method(d.obj, decUninitialize)
	d.asked, d.wait = false, false
	return nil, d.start()
}

// order looks at the slices of a packet for whether the stream has
// pictures out of order, which a B slice says, and for the key frame
// that a decoder waits for.
func (d *Decoder) order(data []byte) {
	for unit := range h264.Units(data) {
		switch h264.Type(unit) {
		case h264.IDR:
			d.asked, d.wait = false, false
		case h264.Slice:
			// The header begins with two numbers: the first macroblock
			// and the type, which is 1 or 6 for a B slice.
			r := bits{data: unit[1:]}
			r.ue()
			if t := r.ue(); t%5 == 1 && !d.reorder {
				d.reorder = true
				d.wait = d.asked
			}
		}
	}
}

// bits reads the bits of the start of a unit, where no byte is one that
// the stream escapes.
type bits struct {
	data []byte
	at   int
}

func (b *bits) bit() uint32 {
	if b.at>>3 >= len(b.data) {
		return 1
	}
	v := uint32(b.data[b.at>>3]>>(7-b.at&7)) & 1
	b.at++
	return v
}

// ue reads a number in the code of H.264 for numbers without a sign.
func (b *bits) ue() uint32 {
	zeros := 0
	for b.bit() == 0 && zeros < 32 {
		zeros++
	}
	v := uint32(0)
	for range zeros {
		v = v<<1 | b.bit()
	}
	return v + 1<<zeros - 1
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
