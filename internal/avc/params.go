package avc

import "fmt"

// The most macroblocks a picture may be wide or high here: 8192 pixels,
// for 5K, 6K and 8K displays. H.264 itself allows more from level 6 on.
const maxMbs = 512

// ScalingLists are the lists a decoder scales coefficients by, in raster
// order.
type ScalingLists struct {
	L4 [6][16]uint8
	L8 [2][64]uint8
}

// SPS is a sequence parameter set.
type SPS struct {
	ID          uint8
	ProfileIDC  uint8
	Constraints uint8
	LevelIDC    uint8

	Log2MaxFrameNum uint8
	POCType         uint8
	Log2MaxPOCLsb   uint8
	// For POCType 1.
	DeltaPicOrderAlwaysZero   bool
	OffsetForNonRefPic        int32
	OffsetForTopToBottomField int32
	OffsetForRefFrame         []int32

	MaxNumRefFrames       uint8
	GapsInFrameNumAllowed bool
	// The size of a picture in macroblocks, and what is cut from its
	// edges, in pixels.
	WidthMbs, HeightMbs                      int
	CropLeft, CropRight, CropTop, CropBottom int
	Direct8x8Inference                       bool

	// HasScaling says that the set has scaling lists of its own, and
	// Scaling is what applies: flat lists without them.
	HasScaling bool
	Scaling    ScalingLists

	// What the set says of its colours, when HasColor is set: the code
	// points of H.273.
	HasColor                    bool
	FullRange                   bool
	Primaries, Transfer, Matrix uint8
}

// Width and Height are the size of the pictures as shown, in pixels.
func (s *SPS) Width() int  { return 16*s.WidthMbs - s.CropLeft - s.CropRight }
func (s *SPS) Height() int { return 16*s.HeightMbs - s.CropTop - s.CropBottom }

// Fits reports whether the pictures are no larger than w by h, both as they
// are shown and as they are decoded. Cropping makes a picture smaller, but
// not the memory it is decoded in, which is whole macroblocks.
func (s *SPS) Fits(w, h int) bool {
	return s.Width() <= w && s.Height() <= h && 16*(s.WidthMbs-1) < w && 16*(s.HeightMbs-1) < h
}

// PPS is a picture parameter set.
type PPS struct {
	ID, SPSID                  uint8
	CABAC                      bool
	BottomFieldPicOrderPresent bool
	// The default sizes of the reference lists, from 1 to 32.
	NumRefIdxL0, NumRefIdxL1  uint8
	WeightedPred              bool
	WeightedBipredIDC         uint8
	PicInitQP, PicInitQS      int8
	ChromaQPIndexOffset       int8
	SecondChromaQPIndexOffset int8
	DeblockingFilterControl   bool
	ConstrainedIntraPred      bool
	RedundantPicCntPresent    bool
	Transform8x8Mode          bool

	// The scaling lists as they were sent, to be resolved against those
	// of the sequence.
	hasScaling bool
	lists      [8]sentList
}

// sentList is a scaling list of a parameter set, in raster order.
type sentList struct {
	present, useDefault bool
	values              [64]uint8
}

// The order in which the coefficients of a block are sent.
var (
	zigzag4 = [16]uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}
	zigzag8 = [64]uint8{
		0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
		12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
		35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
		58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
	}
)

// The default scaling lists of the standard (tables 7-3 and 7-4), in the
// order they would be sent.
var (
	default4Intra = [16]uint8{6, 13, 13, 20, 20, 20, 28, 28, 28, 28, 32, 32, 32, 37, 37, 42}
	default4Inter = [16]uint8{10, 14, 14, 20, 20, 20, 24, 24, 24, 24, 27, 27, 27, 30, 30, 34}
	default8Intra = [64]uint8{
		6, 10, 10, 13, 11, 13, 16, 16, 16, 16, 18, 18, 18, 18, 18, 23,
		23, 23, 23, 23, 23, 25, 25, 25, 25, 25, 25, 25, 27, 27, 27, 27,
		27, 27, 27, 27, 29, 29, 29, 29, 29, 29, 29, 31, 31, 31, 31, 31,
		31, 33, 33, 33, 33, 33, 36, 36, 36, 36, 38, 38, 38, 40, 40, 42,
	}
	default8Inter = [64]uint8{
		9, 13, 13, 15, 13, 15, 17, 17, 17, 17, 19, 19, 19, 19, 19, 21,
		21, 21, 21, 21, 21, 22, 22, 22, 22, 22, 22, 22, 24, 24, 24, 24,
		24, 24, 24, 24, 25, 25, 25, 25, 25, 25, 25, 27, 27, 27, 27, 27,
		27, 28, 28, 28, 28, 28, 30, 30, 30, 30, 32, 32, 32, 33, 33, 35,
	}
)

// defaultList is the default of list i, in raster order.
func defaultList(i int) (l [64]uint8) {
	switch {
	case i < 3:
		for j, v := range default4Intra {
			l[zigzag4[j]] = v
		}
	case i < 6:
		for j, v := range default4Inter {
			l[zigzag4[j]] = v
		}
	case i == 6:
		for j, v := range default8Intra {
			l[zigzag8[j]] = v
		}
	default:
		for j, v := range default8Inter {
			l[zigzag8[j]] = v
		}
	}
	return l
}

// flat are the lists of a stream that sends none.
func flat() (s ScalingLists) {
	for i := range s.L4 {
		for j := range s.L4[i] {
			s.L4[i][j] = 16
		}
	}
	for i := range s.L8 {
		for j := range s.L8[i] {
			s.L8[i][j] = 16
		}
	}
	return s
}

// list reads scaling list i of a parameter set, if it is sent.
func (r *reader) list(i int) (l sentList) {
	if l.present = r.flag(); !l.present {
		return l
	}
	size, scan := 16, zigzag4[:]
	if i >= 6 {
		size, scan = 64, zigzag8[:]
	}
	last, next := int32(8), int32(8)
	for j := range size {
		if next != 0 {
			next = (last + r.seIn(-128, 127) + 256) % 256
			if j == 0 && next == 0 {
				l.useDefault = true
			}
		}
		if next != 0 {
			last = next
		}
		l.values[scan[j]] = uint8(last)
	}
	return l
}

// resolve gives the lists that apply, of those that were sent. A list
// that was not sent is the one before it, but for the first of each kind,
// which is fallback's.
func resolve(sent *[8]sentList, count int, fallback *ScalingLists) (s ScalingLists) {
	s = *fallback
	put := func(i int, l *[64]uint8) {
		if i < 6 {
			copy(s.L4[i][:], l[:16])
		} else {
			copy(s.L8[i-6][:], l[:])
		}
	}
	for i := range count {
		l := &sent[i]
		switch {
		case l.present && l.useDefault:
			d := defaultList(i)
			put(i, &d)
		case l.present:
			put(i, &l.values)
		case i == 0 || i == 3 || i >= 6:
			// The fallback, which is there already.
		default:
			s.L4[i] = s.L4[i-1]
		}
	}
	return s
}

// defaults are the lists that the lists of a sequence fall back to.
func defaults() (s ScalingLists) {
	for i := range 6 {
		d := defaultList(i)
		copy(s.L4[i][:], d[:16])
	}
	for i := range 2 {
		s.L8[i] = defaultList(6 + i)
	}
	return s
}

// ParseSPS reads a sequence parameter set from a NAL unit of type 7.
func ParseSPS(unit []byte) (*SPS, error) {
	if len(unit) < 4 || unit[0]&0x1f != 7 {
		return nil, fmt.Errorf("%w: not a sequence parameter set", ErrSyntax)
	}
	r := &reader{data: Payload(nil, unit)}
	s := &SPS{}
	s.ProfileIDC = uint8(r.u(8))
	s.Constraints = uint8(r.u(8))
	s.LevelIDC = uint8(r.u(8))
	s.ID = uint8(r.ueMax(31))
	s.Scaling = flat()
	switch s.ProfileIDC {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma := r.ueMax(3)
		if chroma == 3 {
			r.flag()
		}
		depthLuma, depthChroma := r.ueMax(6), r.ueMax(6)
		bypass := r.flag()
		if r.flag() {
			count := 8
			if chroma == 3 {
				count = 12
			}
			var sent [8]sentList
			for i := range count {
				l := r.list(min(i, 7))
				if i < 8 {
					sent[i] = l
				}
			}
			d := defaults()
			s.HasScaling, s.Scaling = true, resolve(&sent, 8, &d)
		}
		if r.failed {
			return nil, fmt.Errorf("%w: sequence parameter set", ErrSyntax)
		}
		if chroma != 1 || depthLuma != 0 || depthChroma != 0 || bypass {
			return nil, fmt.Errorf("%w: only 4:2:0 with 8 bits a sample", ErrUnsupported)
		}
	}
	s.Log2MaxFrameNum = uint8(r.ueMax(12)) + 4
	s.POCType = uint8(r.ueMax(2))
	switch s.POCType {
	case 0:
		s.Log2MaxPOCLsb = uint8(r.ueMax(12)) + 4
	case 1:
		s.DeltaPicOrderAlwaysZero = r.flag()
		s.OffsetForNonRefPic = r.se()
		s.OffsetForTopToBottomField = r.se()
		n := r.ueMax(255)
		if r.failed {
			return nil, fmt.Errorf("%w: sequence parameter set", ErrSyntax)
		}
		s.OffsetForRefFrame = make([]int32, n)
		for i := range s.OffsetForRefFrame {
			s.OffsetForRefFrame[i] = r.se()
		}
	}
	s.MaxNumRefFrames = uint8(r.ueMax(16))
	s.GapsInFrameNumAllowed = r.flag()
	s.WidthMbs = int(r.ueMax(maxMbs-1)) + 1
	s.HeightMbs = int(r.ueMax(maxMbs-1)) + 1
	frameMbsOnly := r.flag()
	if !frameMbsOnly {
		r.flag()
	}
	s.Direct8x8Inference = r.flag()
	if r.flag() {
		// In units of two pixels, for 4:2:0 frames.
		s.CropLeft, s.CropRight = 2*int(r.ueMax(8*maxMbs)), 2*int(r.ueMax(8*maxMbs))
		s.CropTop, s.CropBottom = 2*int(r.ueMax(8*maxMbs)), 2*int(r.ueMax(8*maxMbs))
	}
	if r.flag() {
		r.vui(s)
	}
	if r.failed {
		return nil, fmt.Errorf("%w: sequence parameter set", ErrSyntax)
	}
	if !frameMbsOnly {
		return nil, fmt.Errorf("%w: interlaced video", ErrUnsupported)
	}
	if s.Width() <= 0 || s.Height() <= 0 {
		return nil, fmt.Errorf("%w: a picture cropped to nothing", ErrSyntax)
	}
	return s, nil
}

// vui reads what the usability information says of the colours, which
// comes first in it. The rest is not needed here.
func (r *reader) vui(s *SPS) {
	if r.flag() {
		// The aspect ratio of a sample.
		if r.u(8) == 255 {
			r.u(32)
		}
	}
	if r.flag() {
		r.flag()
	}
	if r.flag() {
		r.u(3)
		s.HasColor, s.FullRange = true, r.flag()
		s.Primaries, s.Transfer, s.Matrix = 2, 2, 2
		if r.flag() {
			s.Primaries, s.Transfer, s.Matrix = uint8(r.u(8)), uint8(r.u(8)), uint8(r.u(8))
		}
	}
}

// ParsePPS reads a picture parameter set from a NAL unit of type 8.
func ParsePPS(unit []byte) (*PPS, error) {
	if len(unit) < 2 || unit[0]&0x1f != 8 {
		return nil, fmt.Errorf("%w: not a picture parameter set", ErrSyntax)
	}
	r := &reader{data: Payload(nil, unit)}
	p := &PPS{}
	p.ID = uint8(r.ueMax(255))
	p.SPSID = uint8(r.ueMax(31))
	p.CABAC = r.flag()
	p.BottomFieldPicOrderPresent = r.flag()
	groups := r.ueMax(7)
	if r.failed {
		return nil, fmt.Errorf("%w: picture parameter set", ErrSyntax)
	}
	if groups != 0 {
		return nil, fmt.Errorf("%w: slice groups", ErrUnsupported)
	}
	p.NumRefIdxL0 = uint8(r.ueMax(31)) + 1
	p.NumRefIdxL1 = uint8(r.ueMax(31)) + 1
	p.WeightedPred = r.flag()
	p.WeightedBipredIDC = uint8(r.u(2))
	p.PicInitQP = int8(r.seIn(-26, 25))
	p.PicInitQS = int8(r.seIn(-26, 25))
	p.ChromaQPIndexOffset = int8(r.seIn(-12, 12))
	p.DeblockingFilterControl = r.flag()
	p.ConstrainedIntraPred = r.flag()
	p.RedundantPicCntPresent = r.flag()
	p.SecondChromaQPIndexOffset = p.ChromaQPIndexOffset
	if !r.failed && r.more() {
		p.Transform8x8Mode = r.flag()
		if p.hasScaling = r.flag(); p.hasScaling {
			count := 6
			if p.Transform8x8Mode {
				count = 8
			}
			for i := range count {
				p.lists[i] = r.list(i)
			}
		}
		p.SecondChromaQPIndexOffset = int8(r.seIn(-12, 12))
	}
	if r.failed || p.WeightedBipredIDC == 3 {
		return nil, fmt.Errorf("%w: picture parameter set", ErrSyntax)
	}
	return p, nil
}

// Scaling gives the scaling lists of pictures that use the set, in a
// sequence of s.
func (p *PPS) Scaling(s *SPS) ScalingLists {
	if !p.hasScaling {
		return s.Scaling
	}
	// What a list that was not sent falls back to: the lists of the
	// sequence if it has any, and the defaults.
	fallback := defaults()
	if s.HasScaling {
		fallback = s.Scaling
	}
	count := 6
	if p.Transform8x8Mode {
		count = 8
	}
	out := resolve(&p.lists, count, &fallback)
	if !p.Transform8x8Mode {
		out.L8 = s.Scaling.L8
	}
	return out
}
