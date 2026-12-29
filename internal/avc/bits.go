// Package avc reads what an H.264 decoder that leaves the pictures to
// hardware still has to read itself: parameter sets and slice headers,
// and from them the order of pictures and which of them a picture refers
// to. It reads streams that strangers send, so every value is checked
// against what the standard allows before it is used, and nothing here
// trusts a length or a count from the stream.
//
// Only what a real-time stream has is taken: pictures that are whole
// frames, in 4:2:0 with 8 bits a sample, without slice groups. The rest
// is refused with ErrUnsupported.
package avc

import "errors"

var (
	// ErrSyntax is the error of a unit that is not what the standard
	// says it is: cut short, or with a value out of its range.
	ErrSyntax = errors.New("avc: malformed")
	// ErrUnsupported is the error of a stream that is valid and is not
	// decoded here.
	ErrUnsupported = errors.New("avc: not supported")
)

// Payload returns the bytes of a NAL unit after its first, without the
// bytes that keep start codes out of it: 00 00 03 becomes 00 00. dst is
// reused when it is large enough.
func Payload(dst, unit []byte) []byte {
	dst = dst[:0]
	if len(unit) < 2 {
		return dst
	}
	zeros := 0
	for _, b := range unit[1:] {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		dst = append(dst, b)
	}
	return dst
}

// reader reads bits, the first of a byte being its highest. Reading past
// the end sets failed and gives zeros, so a parser checks once, at its
// end.
type reader struct {
	data   []byte
	pos    int // in bits
	failed bool
}

// bit reads one bit.
func (r *reader) bit() uint32 {
	if r.pos >= 8*len(r.data) {
		r.failed = true
		return 0
	}
	b := r.data[r.pos>>3] >> (7 - r.pos&7) & 1
	r.pos++
	return uint32(b)
}

func (r *reader) flag() bool { return r.bit() == 1 }

// u reads n bits, at most 32, as a number.
func (r *reader) u(n int) uint32 {
	if n < 0 || n > 32 || r.pos+n > 8*len(r.data) {
		r.failed = true
		r.pos = 8 * len(r.data)
		return 0
	}
	var v uint32
	for range n {
		v = v<<1 | uint32(r.data[r.pos>>3]>>(7-r.pos&7)&1)
		r.pos++
	}
	return v
}

// ue reads an unsigned Exp-Golomb code. One of more than 32 bits of
// value fails: no element of the syntax is that large.
func (r *reader) ue() uint32 {
	zeros := 0
	for r.bit() == 0 {
		if r.failed {
			return 0
		}
		if zeros++; zeros > 31 {
			r.failed = true
			return 0
		}
	}
	return uint32(uint64(1)<<zeros - 1 + uint64(r.u(zeros)))
}

// se reads a signed Exp-Golomb code.
func (r *reader) se() int32 {
	v := r.ue()
	if v&1 == 1 {
		return int32(v/2 + 1)
	}
	return -int32(v / 2)
}

// ueMax reads an unsigned code that is at most limit.
func (r *reader) ueMax(limit uint32) uint32 {
	v := r.ue()
	if v > limit {
		r.failed = true
		return 0
	}
	return v
}

// seIn reads a signed code that is from lo to hi.
func (r *reader) seIn(lo, hi int32) int32 {
	v := r.se()
	if v < lo || v > hi {
		r.failed = true
		return 0
	}
	return v
}

// more reports whether there is data before the bit that ends the
// payload: the last bit that is set.
func (r *reader) more() bool {
	last := len(r.data) - 1
	for last >= 0 && r.data[last] == 0 {
		last--
	}
	if last < 0 {
		return false
	}
	b, stop := r.data[last], 7
	for b&1 == 0 {
		b >>= 1
		stop--
	}
	return r.pos < 8*last+stop
}
