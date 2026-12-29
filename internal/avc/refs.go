package avc

import (
	"errors"
	"fmt"
	"slices"
)

// ErrMissingRef is the error of a slice that refers to a picture which
// is not there: one before it was lost.
var ErrMissingRef = errors.New("avc: a reference picture is missing")

// Picture is a decoded picture, as the pictures after it refer to it.
type Picture struct {
	// ID is whatever names the memory of the picture for the decoder.
	ID int
	// FrameNum is the frame number the picture was sent with, and
	// PicNum what a later picture knows it by: that number, less one
	// round of the counter when it is from before the counter wrapped.
	FrameNum uint32
	PicNum   int32
	// LongTerm says that the picture is a long-term reference, known
	// by LongTermIdx.
	LongTerm    bool
	LongTermIdx int
	// The order of the picture among those shown.
	TopPOC, BottomPOC int32
	// Ref says that the picture is a reference.
	Ref bool
}

// Refs keeps the reference pictures of a stream, and the counters that
// the order of its pictures is worked out from.
type Refs struct {
	pics []*Picture
	// maxLongTermIdx is the largest index a long-term picture may have,
	// or -1 when there may be none.
	maxLongTermIdx int

	prevRefFrameNum    uint32
	prevFrameNum       uint32
	prevFrameNumOffset int64
	prevPOCMsb         int64
	prevPOCLsb         int64
	started            bool
}

// Pictures are the reference pictures, in no order.
func (d *Refs) Pictures() []*Picture { return d.pics }

// Reset forgets every picture, and returns them.
func (d *Refs) Reset() []*Picture {
	old := d.pics
	*d = Refs{}
	return old
}

func clamp32(v int64) int32 {
	return int32(max(min(v, 1<<31-1), -1<<31))
}

// Start begins a picture with the header of its first slice. It reports
// in gap whether pictures are missing before it, by the count of frames.
// A picture that is not a key frame cannot start a stream: the error is
// then ErrMissingRef.
func (d *Refs) Start(h *SliceHeader, sps *SPS) (cur *Picture, gap bool, err error) {
	maxFrameNum := uint32(1) << sps.Log2MaxFrameNum
	if h.IDR() {
		d.prevRefFrameNum, d.prevFrameNum, d.prevFrameNumOffset = 0, 0, 0
		d.prevPOCMsb, d.prevPOCLsb = 0, 0
		d.started = true
	} else {
		if !d.started {
			return nil, false, ErrMissingRef
		}
		gap = h.FrameNum != d.prevRefFrameNum && h.FrameNum != (d.prevRefFrameNum+1)%maxFrameNum
	}
	cur = &Picture{ID: -1, FrameNum: h.FrameNum, PicNum: int32(h.FrameNum), Ref: h.RefIDC != 0}

	// The order of the picture (8.2.1), for whole frames.
	offset := int64(0)
	if !h.IDR() {
		offset = d.prevFrameNumOffset
		if d.prevFrameNum > h.FrameNum {
			offset += int64(maxFrameNum)
		}
	}
	switch sps.POCType {
	case 0:
		maxLsb := int64(1) << sps.Log2MaxPOCLsb
		lsb, msb := int64(h.POCLsb), d.prevPOCMsb
		switch {
		case lsb < d.prevPOCLsb && d.prevPOCLsb-lsb >= maxLsb/2:
			msb += maxLsb
		case lsb > d.prevPOCLsb && lsb-d.prevPOCLsb > maxLsb/2:
			msb -= maxLsb
		}
		cur.TopPOC = clamp32(msb + lsb)
		cur.BottomPOC = clamp32(msb + lsb + int64(h.DeltaPOCBottom))
		if cur.Ref {
			// Kept within what any stream reaches, so that a hostile
			// one cannot run the sum out of its type.
			d.prevPOCMsb, d.prevPOCLsb = max(min(msb, 1<<40), -1<<40), lsb
		}
	case 1:
		abs := int64(0)
		if n := len(sps.OffsetForRefFrame); n > 0 {
			abs = offset + int64(h.FrameNum)
		}
		if !cur.Ref && abs > 0 {
			abs--
		}
		expected := int64(0)
		if abs > 0 {
			n := int64(len(sps.OffsetForRefFrame))
			var cycle int64
			for _, o := range sps.OffsetForRefFrame {
				cycle += int64(o)
			}
			expected = (abs - 1) / n * cycle
			for _, o := range sps.OffsetForRefFrame[:(abs-1)%n+1] {
				expected += int64(o)
			}
		}
		if !cur.Ref {
			expected += int64(sps.OffsetForNonRefPic)
		}
		top := expected + int64(h.DeltaPOC[0])
		cur.TopPOC = clamp32(top)
		cur.BottomPOC = clamp32(top + int64(sps.OffsetForTopToBottomField) + int64(h.DeltaPOC[1]))
	case 2:
		v := int64(0)
		if !h.IDR() {
			v = 2 * (offset + int64(h.FrameNum))
			if !cur.Ref {
				v--
			}
		}
		cur.TopPOC, cur.BottomPOC = clamp32(v), clamp32(v)
	}
	d.prevFrameNum = h.FrameNum
	d.prevFrameNumOffset = min(offset, 1<<40)

	// What the pictures before are known by, from this one (8.2.4.1).
	for _, p := range d.pics {
		if !p.LongTerm {
			p.PicNum = int32(p.FrameNum)
			if p.FrameNum > h.FrameNum {
				p.PicNum -= int32(maxFrameNum)
			}
		}
	}
	return cur, gap, nil
}

// List0 gives the pictures that a P slice refers to, in the order it
// numbers them. An entry is nil where the stream has a place and no
// picture, which a valid stream does not refer to. The error is
// ErrMissingRef when the slice names a picture that is not there.
func (d *Refs) List0(h *SliceHeader, sps *SPS) ([]*Picture, error) {
	size := int(h.NumRefIdx[0])
	// Short-term pictures from the latest back, then long-term ones
	// from the lowest index up (8.2.4.2.1).
	var short, long []*Picture
	for _, p := range d.pics {
		if p.LongTerm {
			long = append(long, p)
		} else {
			short = append(short, p)
		}
	}
	slices.SortFunc(short, func(a, b *Picture) int { return int(b.PicNum) - int(a.PicNum) })
	slices.SortFunc(long, func(a, b *Picture) int { return a.LongTermIdx - b.LongTermIdx })
	list := append(short, long...)
	// One place more than the list has, for the reordering.
	list = append(list, make([]*Picture, max(size+1-len(list), 0))...)[:size+1]

	// The reordering (8.2.4.3).
	maxPicNum := int32(1) << sps.Log2MaxFrameNum
	pred, at := int32(h.FrameNum), 0
	for _, m := range h.Mods[0] {
		var pic *Picture
		if m.Op == 2 {
			for _, p := range d.pics {
				if p.LongTerm && p.LongTermIdx == int(m.Value) {
					pic = p
				}
			}
		} else {
			diff := int64(m.Value) + 1
			if diff > int64(maxPicNum) {
				return nil, fmt.Errorf("%w: a reordering of %d pictures", ErrSyntax, diff)
			}
			if m.Op == 0 {
				if pred -= int32(diff); pred < 0 {
					pred += maxPicNum
				}
			} else {
				if pred += int32(diff); pred >= maxPicNum {
					pred -= maxPicNum
				}
			}
			num := pred
			if num > int32(h.FrameNum) {
				num -= maxPicNum
			}
			for _, p := range d.pics {
				if !p.LongTerm && p.PicNum == num {
					pic = p
				}
			}
		}
		if pic == nil {
			return nil, ErrMissingRef
		}
		if at >= size {
			return nil, fmt.Errorf("%w: a reordering longer than the list", ErrSyntax)
		}
		copy(list[at+1:], list[at:size])
		list[at] = pic
		at++
		n := at
		for c := at; c <= size; c++ {
			if list[c] != pic {
				list[n] = list[c]
				n++
			}
		}
		// What the picture left behind where it was.
		for ; n <= size; n++ {
			list[n] = nil
		}
	}
	return list[:size], nil
}

// Finish ends a picture: it says which pictures are references from now
// on (8.2.5), and returns those that no longer are. cur is the picture
// of Start, with its ID set.
func (d *Refs) Finish(h *SliceHeader, sps *SPS, cur *Picture) (dropped []*Picture, err error) {
	if !cur.Ref {
		return nil, nil
	}
	d.prevRefFrameNum = h.FrameNum
	drop := func(keep func(*Picture) bool) {
		kept := d.pics[:0]
		for _, p := range d.pics {
			if keep(p) {
				kept = append(kept, p)
			} else {
				dropped = append(dropped, p)
			}
		}
		clear(d.pics[len(kept):])
		d.pics = kept
	}
	limit := max(int(sps.MaxNumRefFrames), 1)

	switch {
	case h.IDR():
		drop(func(*Picture) bool { return false })
		d.maxLongTermIdx = -1
		if h.LongTermReference {
			cur.LongTerm, cur.LongTermIdx, d.maxLongTermIdx = true, 0, 0
		}
	case h.Adaptive:
		for _, m := range h.MMCOs {
			num := int32(h.FrameNum) - int32(min(m.A, 1<<17)) - 1
			switch m.Op {
			case 1:
				drop(func(p *Picture) bool { return p.LongTerm || p.PicNum != num })
			case 2:
				drop(func(p *Picture) bool { return !p.LongTerm || p.LongTermIdx != int(m.A) })
			case 3:
				if int(m.B) > d.maxLongTermIdx {
					return dropped, fmt.Errorf("%w: long-term index %d", ErrSyntax, m.B)
				}
				// The index is taken from whatever has it.
				drop(func(p *Picture) bool { return !p.LongTerm || p.LongTermIdx != int(m.B) })
				for _, p := range d.pics {
					if !p.LongTerm && p.PicNum == num {
						p.LongTerm, p.LongTermIdx = true, int(m.B)
					}
				}
			case 4:
				d.maxLongTermIdx = int(min(m.A, 17)) - 1
				drop(func(p *Picture) bool { return !p.LongTerm || p.LongTermIdx <= d.maxLongTermIdx })
			case 5:
				drop(func(*Picture) bool { return false })
				d.maxLongTermIdx = -1
				// The picture counts as the first of a new stream.
				low := min(cur.TopPOC, cur.BottomPOC)
				cur.TopPOC, cur.BottomPOC = cur.TopPOC-low, cur.BottomPOC-low
				cur.FrameNum, cur.PicNum = 0, 0
				d.prevRefFrameNum, d.prevFrameNum, d.prevFrameNumOffset = 0, 0, 0
				d.prevPOCMsb, d.prevPOCLsb = 0, int64(cur.TopPOC)
			case 6:
				if int(m.A) > d.maxLongTermIdx {
					return dropped, fmt.Errorf("%w: long-term index %d", ErrSyntax, m.A)
				}
				drop(func(p *Picture) bool { return !p.LongTerm || p.LongTermIdx != int(m.A) })
				cur.LongTerm, cur.LongTermIdx = true, int(m.A)
			}
		}
		if len(d.pics) >= limit {
			return dropped, fmt.Errorf("%w: more reference pictures than the stream allows", ErrSyntax)
		}
	default:
		// The oldest short-term picture makes room.
		if len(d.pics) >= limit {
			var oldest *Picture
			for _, p := range d.pics {
				if !p.LongTerm && (oldest == nil || p.PicNum < oldest.PicNum) {
					oldest = p
				}
			}
			if oldest == nil {
				return dropped, fmt.Errorf("%w: no room for a reference picture", ErrSyntax)
			}
			drop(func(p *Picture) bool { return p != oldest })
		}
	}
	d.pics = append(d.pics, cur)
	return dropped, nil
}
