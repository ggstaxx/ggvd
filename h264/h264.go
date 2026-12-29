// Package h264 takes apart the H.264 byte stream that encoders write and
// decoders read: what a packetizer for RTP, or a container, starts from.
package h264

import "iter"

// UnitType is the kind of a NAL unit: the low five bits of its first
// byte.
type UnitType uint8

// The kinds of unit a real-time stream has.
const (
	// Slice is a coded slice of a picture that is not a key frame.
	Slice UnitType = 1
	// IDR is a coded slice of a key frame.
	IDR UnitType = 5
	// SEI is supplemental information, which decoding does not need.
	SEI UnitType = 6
	// SPS is a sequence parameter set.
	SPS UnitType = 7
	// PPS is a picture parameter set.
	PPS UnitType = 8
	// AUD is an access unit delimiter.
	AUD UnitType = 9
)

// Type is the kind of a unit, as Units yields them. An empty unit has
// kind zero.
func Type(unit []byte) UnitType {
	if len(unit) == 0 {
		return 0
	}
	return UnitType(unit[0] & 0x1f)
}

// Units walks the NAL units of data, which is in the byte stream format
// of Annex B: each unit after a start code of 00 00 01 or 00 00 00 01.
// A unit is yielded without its start code, with the bytes that keep
// start codes out of it left in, as RTP carries it. The units are parts
// of data, not copies.
func Units(data []byte) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		start := next(data, 0)
		for start >= 0 {
			end := next(data, start)
			unit := data[start:]
			if end >= 0 {
				// The start code ahead, and the zero bytes before it.
				stop := end - 3
				for stop > start && data[stop-1] == 0 {
					stop--
				}
				unit = data[start:stop]
			} else {
				// Zero bytes may trail the last unit.
				for len(unit) > 0 && unit[len(unit)-1] == 0 {
					unit = unit[:len(unit)-1]
				}
			}
			if len(unit) > 0 && !yield(unit) {
				return
			}
			start = end
		}
	}
}

// next is the offset of the first byte after the first start code at or
// after from, or -1.
func next(data []byte, from int) int {
	for i := from; i+2 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			return i + 3
		}
	}
	return -1
}

// IsKey says whether an access unit holds a key frame: a picture that is
// decoded without any before it.
func IsKey(data []byte) bool {
	for unit := range Units(data) {
		if Type(unit) == IDR {
			return true
		}
	}
	return false
}

// ParameterSets returns the first sequence and picture parameter sets of
// an access unit, or nil for one it does not have. A key frame of the
// encoders of ggvd has both. They are parts of data, not copies.
func ParameterSets(data []byte) (sps, pps []byte) {
	for unit := range Units(data) {
		switch Type(unit) {
		case SPS:
			if sps == nil {
				sps = unit
			}
		case PPS:
			if pps == nil {
				pps = unit
			}
		}
	}
	return sps, pps
}
