package portal

import (
	"encoding/binary"

	"github.com/ggstaxx/ggvd"
)

// PipeWire's parameters are SPA pods: a size, a type, and a body padded
// to eight bytes, in the byte order of the machine. C builds them with
// macros of its headers; here they are written as bytes. The numbers are
// those of spa/utils/type.h and spa/param of PipeWire 1.x, which do not
// change.
const (
	podID        = 3
	podInt       = 4
	podRectangle = 10
	podFraction  = 11
	podObject    = 15
	podChoice    = 19

	choiceNone  = 0
	choiceRange = 1
	choiceEnum  = 3

	objectFormat  = 0x40003
	objectBuffers = 0x40004
	objectMeta    = 0x40005

	paramEnumFormat = 3
	paramFormat     = 4
	paramBuffers    = 5
	paramMeta       = 6

	keyMediaType    = 1
	keyMediaSubtype = 2
	keyVideoFormat  = 0x20001
	keyVideoSize    = 0x20003
	keyVideoRate    = 0x20004

	mediaTypeVideo  = 2
	mediaSubtypeRaw = 1

	keyBuffersDataType = 6
	keyMetaType        = 1
	keyMetaSize        = 2
	metaHeader         = 1
	metaHeaderSize     = 32

	dataMemPtr = 1
	dataMemFd  = 2
)

// The video formats of spa/param/video/raw.h that frames are taken in,
// in the order they are asked for.
var videoFormats = []struct {
	spa    uint32
	format ggvd.PixelFormat
}{
	{8, ggvd.FormatBGRX},
	{12, ggvd.FormatBGRA},
	{7, ggvd.FormatRGBX},
	{11, ggvd.FormatRGBA},
}

var order = binary.NativeEndian

// value makes a pod of a type from the words of its body.
func value(typ uint32, body ...uint32) []byte {
	b := make([]byte, 0, 8+4*len(body)+4)
	b = order.AppendUint32(b, uint32(4*len(body)))
	b = order.AppendUint32(b, typ)
	for _, w := range body {
		b = order.AppendUint32(b, w)
	}
	return pad(b)
}

func pad(b []byte) []byte {
	for len(b)%8 != 0 {
		b = append(b, 0)
	}
	return b
}

// choice makes a pod that offers values of one type, each of words
// words: the one preferred first, and then the others, or the least and
// the most of a range.
func choice(kind, typ uint32, words int, values ...uint32) []byte {
	body := []uint32{kind, 0, uint32(4 * words), typ}
	return value(podChoice, append(body, values...)...)
}

// prop is a property of an object: its key and its value.
type prop struct {
	key   uint32
	value []byte
}

// object makes an object pod of a type, for a parameter.
func object(typ, id uint32, props ...prop) []byte {
	body := order.AppendUint32(nil, typ)
	body = order.AppendUint32(body, id)
	for _, p := range props {
		body = order.AppendUint32(body, p.key)
		body = order.AppendUint32(body, 0)
		body = append(body, p.value...)
	}
	b := order.AppendUint32(nil, uint32(len(body)))
	b = order.AppendUint32(b, podObject)
	return pad(append(b, body...))
}

// enumFormat is the parameter that says what video is taken: raw, in one
// of the formats above, of any size and rate.
func enumFormat() []byte {
	formats := []uint32{videoFormats[0].spa}
	for _, f := range videoFormats {
		formats = append(formats, f.spa)
	}
	return object(objectFormat, paramEnumFormat,
		prop{keyMediaType, value(podID, mediaTypeVideo)},
		prop{keyMediaSubtype, value(podID, mediaSubtypeRaw)},
		prop{keyVideoFormat, choice(choiceEnum, podID, 1, formats...)},
		prop{keyVideoSize, choice(choiceRange, podRectangle, 2, 1920, 1080, 1, 1, 16384, 16384)},
		prop{keyVideoRate, choice(choiceRange, podFraction, 2, 0, 1, 0, 1, 1000, 1)},
	)
}

// buffersParam asks for buffers in memory that can be mapped, and
// metaParam for the header that carries the time of a frame.
func buffersParam() []byte {
	return object(objectBuffers, paramBuffers,
		prop{keyBuffersDataType, value(podInt, 1<<dataMemPtr|1<<dataMemFd)})
}

func metaParam() []byte {
	return object(objectMeta, paramMeta,
		prop{keyMetaType, value(podID, metaHeader)},
		prop{keyMetaSize, value(podInt, metaHeaderSize)})
}

// videoFormat is what a Format parameter settles on.
type videoFormat struct {
	format        ggvd.PixelFormat
	width, height int
}

// parseFormat reads the format and the size out of a Format object. ok
// is false for what is not raw video in a format that was asked for.
func parseFormat(pod []byte) (f videoFormat, ok bool) {
	if len(pod) < 16 || order.Uint32(pod[4:]) != podObject {
		return f, false
	}
	end := 8 + int(order.Uint32(pod))
	if end > len(pod) || order.Uint32(pod[8:]) != objectFormat {
		return f, false
	}
	haveFormat := false
	for at := 16; at+16 <= end; {
		key := order.Uint32(pod[at:])
		size, typ := int(order.Uint32(pod[at+8:])), order.Uint32(pod[at+12:])
		body := at + 16
		if body+size > end {
			return f, false
		}
		at = body + (size+7)&^7
		// A choice of one is that one.
		if typ == podChoice && size >= 16 {
			typ = order.Uint32(pod[body+12:])
			size = int(order.Uint32(pod[body+8:]))
			body += 16
			if body+size > end {
				return f, false
			}
		}
		switch {
		case key == keyMediaType && typ == podID && size >= 4:
			if order.Uint32(pod[body:]) != mediaTypeVideo {
				return f, false
			}
		case key == keyMediaSubtype && typ == podID && size >= 4:
			if order.Uint32(pod[body:]) != mediaSubtypeRaw {
				return f, false
			}
		case key == keyVideoFormat && typ == podID && size >= 4:
			for _, known := range videoFormats {
				if known.spa == order.Uint32(pod[body:]) {
					f.format, haveFormat = known.format, true
				}
			}
		case key == keyVideoSize && typ == podRectangle && size >= 8:
			f.width, f.height = int(order.Uint32(pod[body:])), int(order.Uint32(pod[body+4:]))
		}
	}
	return f, haveFormat && f.width > 0 && f.height > 0
}
