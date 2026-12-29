package avc

import (
	"errors"
	"fmt"
)

// ErrMissingSet is the error of a slice whose parameter sets were not
// seen: they were lost, or the stream was joined after them.
var ErrMissingSet = errors.New("avc: a slice without its parameter sets")

// headerBytes is how much of a slice is looked at for its header, which
// is far shorter.
const headerBytes = 1024

// Sets are the parameter sets seen so far, by their numbers.
type Sets struct {
	sps [32]*SPS
	pps [256]*PPS
}

func (s *Sets) PutSPS(v *SPS) { s.sps[v.ID] = v }
func (s *Sets) PutPPS(v *PPS) { s.pps[v.ID] = v }

// SPS returns sequence parameter set id, or nil.
func (s *Sets) SPS(id uint8) *SPS {
	if int(id) >= len(s.sps) {
		return nil
	}
	return s.sps[id]
}

// The kinds of slice.
const (
	SliceP  = 0
	SliceB  = 1
	SliceI  = 2
	SliceSP = 3
	SliceSI = 4
)

// RefMod is a step of the reordering of a reference list: Op 0 and 1
// take the picture whose number is Value+1 below or above the one before,
// and Op 2 the long-term picture numbered Value.
type RefMod struct {
	Op    uint8
	Value uint32
}

// MMCO is a memory management control operation, with its one or two
// values in the order of the syntax.
type MMCO struct {
	Op   uint8
	A, B uint32
}

// Weight is the explicit weighting of one reference picture.
type Weight struct {
	Luma, Chroma               bool
	LumaWeight, LumaOffset     int16
	ChromaWeight, ChromaOffset [2]int16
}

// SliceHeader is the header of a slice.
type SliceHeader struct {
	NALType, RefIDC uint8
	FirstMb         uint32
	// Type is one of the five kinds of slice.
	Type     uint8
	PPSID    uint8
	FrameNum uint32
	IDRPicID uint32

	POCLsb         uint32
	DeltaPOCBottom int32
	DeltaPOC       [2]int32
	RedundantPic   uint32

	DirectSpatialMvPred bool
	// NumRefIdx is the size of each reference list that the slice
	// uses, and zero for one that it does not.
	NumRefIdx [2]uint8
	Mods      [2][]RefMod

	HasWeights                     bool
	LumaLog2Denom, ChromaLog2Denom uint8
	Weights                        [2][]Weight

	// For a key frame.
	NoOutputOfPriorPics, LongTermReference bool
	// Adaptive says that MMCOs say which pictures stay references.
	Adaptive bool
	MMCOs    []MMCO

	CABACInitIDC                    uint8
	QPDelta                         int8
	DisableDeblocking               uint8
	AlphaOffsetDiv2, BetaOffsetDiv2 int8

	// DataBitOffset is where the data of the slice begins, in bits from
	// the start of the unit, counted without the bytes that keep start
	// codes out of it.
	DataBitOffset int
}

// IDR reports whether the slice is of a key frame.
func (h *SliceHeader) IDR() bool { return h.NALType == 5 }

// ParseSliceHeader reads the header of a slice from a NAL unit of type 1
// or 5, with the parameter sets it names. The error is ErrMissingSet
// when they were not seen.
func ParseSliceHeader(unit []byte, sets *Sets) (*SliceHeader, *SPS, *PPS, error) {
	if len(unit) < 2 || unit[0]&0x80 != 0 {
		return nil, nil, nil, fmt.Errorf("%w: slice", ErrSyntax)
	}
	h := &SliceHeader{NALType: unit[0] & 0x1f, RefIDC: unit[0] >> 5 & 3}
	if h.NALType != 1 && h.NALType != 5 {
		return nil, nil, nil, fmt.Errorf("%w: not a slice", ErrSyntax)
	}
	if h.IDR() && h.RefIDC == 0 {
		return nil, nil, nil, fmt.Errorf("%w: a key frame that is no reference", ErrSyntax)
	}
	r := &reader{data: Payload(nil, unit[:min(len(unit), headerBytes)])}
	fail := func() (*SliceHeader, *SPS, *PPS, error) {
		return nil, nil, nil, fmt.Errorf("%w: slice header", ErrSyntax)
	}

	h.FirstMb = r.ueMax(maxMbs*maxMbs - 1)
	kind := r.ueMax(9)
	h.Type = uint8(kind % 5)
	h.PPSID = uint8(r.ueMax(255))
	if r.failed {
		return fail()
	}
	pps := sets.pps[h.PPSID]
	if pps == nil || sets.sps[pps.SPSID] == nil {
		return nil, nil, nil, ErrMissingSet
	}
	sps := sets.sps[pps.SPSID]
	if h.Type == SliceSP || h.Type == SliceSI {
		return nil, nil, nil, fmt.Errorf("%w: switching slices", ErrUnsupported)
	}
	if h.IDR() && h.Type != SliceI {
		return fail()
	}
	if int(h.FirstMb) >= sps.WidthMbs*sps.HeightMbs {
		return fail()
	}

	h.FrameNum = r.u(int(sps.Log2MaxFrameNum))
	if h.IDR() {
		h.IDRPicID = r.ueMax(65535)
	}
	switch sps.POCType {
	case 0:
		h.POCLsb = r.u(int(sps.Log2MaxPOCLsb))
		if pps.BottomFieldPicOrderPresent {
			h.DeltaPOCBottom = r.se()
		}
	case 1:
		if !sps.DeltaPicOrderAlwaysZero {
			h.DeltaPOC[0] = r.se()
			if pps.BottomFieldPicOrderPresent {
				h.DeltaPOC[1] = r.se()
			}
		}
	}
	if pps.RedundantPicCntPresent {
		h.RedundantPic = r.ueMax(127)
	}
	if h.Type == SliceB {
		h.DirectSpatialMvPred = r.flag()
	}
	if h.Type == SliceP || h.Type == SliceB {
		h.NumRefIdx[0] = pps.NumRefIdxL0
		if h.Type == SliceB {
			h.NumRefIdx[1] = pps.NumRefIdxL1
		}
		if r.flag() {
			h.NumRefIdx[0] = uint8(r.ueMax(31)) + 1
			if h.Type == SliceB {
				h.NumRefIdx[1] = uint8(r.ueMax(31)) + 1
			}
		}
	}
	lists := 0
	switch h.Type {
	case SliceP:
		lists = 1
	case SliceB:
		lists = 2
	}
	for l := range lists {
		if !r.flag() {
			continue
		}
		for !r.failed {
			op := r.ueMax(3)
			if op == 3 {
				break
			}
			// A list is reordered in at most as many steps as it is
			// long.
			if len(h.Mods[l]) >= int(h.NumRefIdx[l]) {
				return fail()
			}
			h.Mods[l] = append(h.Mods[l], RefMod{Op: uint8(op), Value: r.ueMax(1<<17 - 1)})
		}
	}
	if pps.WeightedPred && h.Type == SliceP || pps.WeightedBipredIDC == 1 && h.Type == SliceB {
		h.HasWeights = true
		h.LumaLog2Denom = uint8(r.ueMax(7))
		h.ChromaLog2Denom = uint8(r.ueMax(7))
		for l := range lists {
			h.Weights[l] = make([]Weight, h.NumRefIdx[l])
			for i := range h.Weights[l] {
				w := &h.Weights[l][i]
				w.LumaWeight = 1 << h.LumaLog2Denom
				w.ChromaWeight = [2]int16{1 << h.ChromaLog2Denom, 1 << h.ChromaLog2Denom}
				if w.Luma = r.flag(); w.Luma {
					w.LumaWeight, w.LumaOffset = int16(r.seIn(-128, 127)), int16(r.seIn(-128, 127))
				}
				if w.Chroma = r.flag(); w.Chroma {
					for c := range 2 {
						w.ChromaWeight[c], w.ChromaOffset[c] = int16(r.seIn(-128, 127)), int16(r.seIn(-128, 127))
					}
				}
			}
		}
	}
	if h.RefIDC != 0 {
		if h.IDR() {
			h.NoOutputOfPriorPics = r.flag()
			h.LongTermReference = r.flag()
		} else if h.Adaptive = r.flag(); h.Adaptive {
			for !r.failed {
				op := r.ueMax(6)
				if op == 0 {
					break
				}
				// More operations than there are pictures to mark
				// twice over is not a stream.
				if len(h.MMCOs) >= 66 {
					return fail()
				}
				m := MMCO{Op: uint8(op)}
				switch op {
				case 1, 2, 4, 6:
					m.A = r.ueMax(1<<17 - 1)
				case 3:
					m.A, m.B = r.ueMax(1<<17-1), r.ueMax(1<<17-1)
				}
				h.MMCOs = append(h.MMCOs, m)
			}
		}
	}
	if pps.CABAC && h.Type != SliceI {
		h.CABACInitIDC = uint8(r.ueMax(2))
	}
	h.QPDelta = int8(r.seIn(-int32(pps.PicInitQP)-26, 25-int32(pps.PicInitQP)))
	if pps.DeblockingFilterControl {
		h.DisableDeblocking = uint8(r.ueMax(2))
		if h.DisableDeblocking != 1 {
			h.AlphaOffsetDiv2 = int8(r.seIn(-6, 6))
			h.BetaOffsetDiv2 = int8(r.seIn(-6, 6))
		}
	}
	if r.failed {
		return fail()
	}
	h.DataBitOffset = 8 + r.pos
	return h, sps, pps, nil
}
