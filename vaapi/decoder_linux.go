//go:build linux

package vaapi

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/internal/avc"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// The decoder reads the parameter sets and the slice headers itself, with
// package avc, keeps the reference pictures as the standard says, and
// hands each slice to the driver with what it found (va.h, "H.264
// decoding"): the GPU does the rest.

const (
	entrypointVLD = 1

	bufPicParam   = 0
	bufIQMatrix   = 1
	bufSliceParam = 4
	bufSliceData  = 5

	picInvalid   = 1
	picShortTerm = 8
	picLongTerm  = 16

	// maxSurfaces is the most surfaces a decoder makes: the reference
	// pictures of a stream, and the one being decoded.
	maxSurfaces = 17
)

type picParamH264 struct {
	curr                 pictureH264
	refs                 [16]pictureH264
	widthMbsMinus1       uint16
	heightMbsMinus1      uint16
	bitDepthLumaMinus8   uint8
	bitDepthChromaMinus8 uint8
	numRefFrames         uint8
	seqFields            uint32
	// Slice groups, which no driver takes.
	_                    [4]uint8
	picInitQPMinus26     int8
	picInitQSMinus26     int8
	chromaQPIndexOffset  int8
	secondChromaQPOffset int8
	picFields            uint32
	frameNum             uint16
	_                    [8]uint32
}

type iqMatrixH264 struct {
	list4 [6][16]uint8
	list8 [2][64]uint8
	_     [4]uint32
}

type sliceParamH264 struct {
	dataSize, dataOffset, dataFlag uint32
	dataBitOffset, firstMb         uint16
	sliceType                      uint8
	directSpatialMvPred            uint8
	numRefIdxL0Minus1              uint8
	numRefIdxL1Minus1              uint8
	cabacInitIDC                   uint8
	qpDelta                        int8
	disableDeblocking              uint8
	alphaC0OffsetDiv2              int8
	betaOffsetDiv2                 int8
	list0, list1                   [32]pictureH264
	lumaLog2Denom, chromaLog2Denom uint8
	lumaWeightL0Flag               uint8
	lumaWeightL0                   [32]int16
	lumaOffsetL0                   [32]int16
	chromaWeightL0Flag             uint8
	chromaWeightL0                 [32][2]int16
	chromaOffsetL0                 [32][2]int16
	lumaWeightL1Flag               uint8
	lumaWeightL1                   [32]int16
	lumaOffsetL1                   [32]int16
	chromaWeightL1Flag             uint8
	chromaWeightL1                 [32][2]int16
	chromaOffsetL1                 [32][2]int16
	_                              [4]uint32
}

// Decoder is a VA-API decoder of H.264. It implements ggvd.Decoder. The
// frames it lends are NV12, in CPU memory.
//
// It decodes what a call sends: pictures that are whole frames, in 4:2:0
// with 8 bits a sample, of the Constrained Baseline, Main and High
// profiles, without B slices. For another stream Decode returns an error
// that wraps ggvd.ErrUnsupported, and a software decoder is to take
// over.
type Decoder struct {
	d      *display
	o      DecoderOptions
	closed bool

	sets avc.Sets
	refs avc.Refs
	// needKey says that nothing is decoded before the next key frame.
	needKey bool

	// The sequence the context was made for, when config is valid.
	sps             *avc.SPS
	profile         uint32
	config, context uint32
	// surfaces are the pictures, and used says which hold one that is
	// still needed.
	surfaces []uint32
	used     []bool

	// The picture being decoded: its surface, and whether the driver
	// was begun on it.
	cur    *avc.Picture
	curSPS *avc.SPS
	last   *avc.SliceHeader
	begun  bool
	pool   ggvd.Pool
	// exp makes the frames in GPU memory, and noExport says that the
	// device made none.
	exp      *exporter
	noExport bool
}

var _ ggvd.Decoder = (*Decoder)(nil)

// NewDecoder makes a decoder. The error wraps ggvd.ErrUnavailable when no
// device decodes H.264.
func NewDecoder(o DecoderOptions) (*Decoder, error) {
	v, err := load()
	if err != nil {
		return nil, err
	}
	errs := []error{fmt.Errorf("vaapi: %w: no device decodes H.264", ggvd.ErrUnavailable)}
	for _, node := range renderNodes(o.Device) {
		d, err := openDisplay(v, node)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		dec := &Decoder{d: d, o: o, config: invalidID, context: invalidID}
		if dec.o.MaxWidth <= 0 {
			dec.o.MaxWidth = 3840
		}
		if dec.o.MaxHeight <= 0 {
			dec.o.MaxHeight = 2160
		}
		// A device that decodes the profile every stream may be sent
		// as decodes the others.
		if !dec.decodes(profileH264High) && !dec.decodes(profileH264ConstrainedBaseline) {
			d.close()
			errs = append(errs, fmt.Errorf("%s: %w: no H.264 decoding", node, ggvd.ErrUnavailable))
			continue
		}
		runtime.SetFinalizer(dec, func(dec *Decoder) { dec.Close() })
		return dec, nil
	}
	return nil, errors.Join(errs...)
}

func (d *Decoder) dpy() uintptr { return uintptr(d.d.dpy) }

// decodes reports whether the device decodes a profile.
func (d *Decoder) decodes(profile uint32) bool {
	v := d.d.va
	n := int32(dl.Call(v.maxNumEntrypoints, d.dpy()))
	entrypoints := make([]int32, max(n, 16))
	if d.d.check("vaQueryConfigEntrypoints", dl.Call(v.queryConfigEntrypoints, d.dpy(), uintptr(profile), uintptr(unsafe.Pointer(&entrypoints[0])), uintptr(unsafe.Pointer(&n)))) != nil {
		return false
	}
	for _, e := range entrypoints[:min(int(n), len(entrypoints))] {
		if e == entrypointVLD {
			return true
		}
	}
	return false
}

// profileOf is the VA profile that decodes a sequence, or false.
func profileOf(s *avc.SPS) (uint32, bool) {
	switch s.ProfileIDC {
	case 66:
		// Baseline, of which the driver has the part without slice
		// groups, and slice groups are refused before this.
		return profileH264ConstrainedBaseline, true
	case 77:
		return profileH264Main, true
	case 100:
		return profileH264High, true
	}
	return 0, false
}

// configure makes the config, the context and the surfaces for a
// sequence, if those there are for another.
func (d *Decoder) configure(s *avc.SPS) error {
	profile, ok := profileOf(s)
	if !ok {
		return fmt.Errorf("vaapi: %w: H.264 profile %d", ggvd.ErrUnsupported, s.ProfileIDC)
	}
	if !s.Fits(d.o.MaxWidth, d.o.MaxHeight) {
		return fmt.Errorf("vaapi: %w: pictures of %dx%d in %dx%d", ggvd.ErrUnsupported, s.Width(), s.Height(), 16*s.WidthMbs, 16*s.HeightMbs)
	}
	if s.WidthMbs*s.HeightMbs > 1<<16 {
		// VA-API has 16 bits for the first macroblock of a slice.
		return fmt.Errorf("vaapi: %w: pictures of %d macroblocks", ggvd.ErrUnsupported, s.WidthMbs*s.HeightMbs)
	}
	if d.sps != nil && d.profile == profile && d.sps.WidthMbs == s.WidthMbs && d.sps.HeightMbs == s.HeightMbs {
		d.sps = s
		return nil
	}
	d.unconfigure()
	v := d.d.va
	if !d.decodes(profile) {
		// High decodes what the lower profiles have.
		if profile = profileH264High; !d.decodes(profile) {
			return fmt.Errorf("vaapi: %w: the device does not decode H.264 profile %d", ggvd.ErrUnsupported, s.ProfileIDC)
		}
	}
	attrib := configAttrib{typ: attribRTFormat, value: rtFormatYUV420}
	if err := d.d.check("vaCreateConfig", dl.Call(v.createConfig, d.dpy(), uintptr(profile), entrypointVLD, uintptr(unsafe.Pointer(&attrib)), 1, uintptr(unsafe.Pointer(&d.config)))); err != nil {
		d.config = invalidID
		return fmt.Errorf("%w: %w", ggvd.ErrUnsupported, err)
	}
	w, h := uintptr(16*s.WidthMbs), uintptr(16*s.HeightMbs)
	if err := d.d.check("vaCreateContext", dl.Call(v.createContext, d.dpy(), uintptr(d.config), w, h, progressive, 0, 0, uintptr(unsafe.Pointer(&d.context)))); err != nil {
		d.context = invalidID
		d.unconfigure()
		// A size the device does not decode, most likely.
		return fmt.Errorf("%w: %dx%d: %w", ggvd.ErrUnsupported, w, h, err)
	}
	d.sps, d.profile = s, profile
	return nil
}

// unconfigure lets go of the context and of every surface.
func (d *Decoder) unconfigure() {
	v := d.d.va
	d.refs.Reset()
	d.cur, d.begun = nil, false
	d.closeExporter()
	if d.context != invalidID {
		dl.Call(v.destroyContext, d.dpy(), uintptr(d.context))
		d.context = invalidID
	}
	if len(d.surfaces) > 0 {
		dl.Call(v.destroySurfaces, d.dpy(), uintptr(unsafe.Pointer(&d.surfaces[0])), uintptr(len(d.surfaces)))
		d.surfaces, d.used = nil, nil
	}
	if d.config != invalidID {
		dl.Call(v.destroyConfig, d.dpy(), uintptr(d.config))
		d.config = invalidID
	}
	d.sps = nil
}

// surface gives the index of a surface that holds no picture, making one
// when there is none.
func (d *Decoder) surface() (int, error) {
	for i, used := range d.used {
		if !used {
			d.used[i] = true
			return i, nil
		}
	}
	if len(d.surfaces) >= maxSurfaces {
		return 0, errors.New("vaapi: the decoder is out of surfaces")
	}
	var id uint32
	w, h := uintptr(16*d.sps.WidthMbs), uintptr(16*d.sps.HeightMbs)
	if err := d.d.check("vaCreateSurfaces", dl.Call(d.d.va.createSurfaces, d.dpy(), rtFormatYUV420, w, h, uintptr(unsafe.Pointer(&id)), 1, 0, 0)); err != nil {
		return 0, err
	}
	d.surfaces, d.used = append(d.surfaces, id), append(d.used, true)
	return len(d.surfaces) - 1, nil
}

// lose gives up the pictures there are: nothing is decoded before the
// next key frame.
func (d *Decoder) lose() {
	d.abort()
	d.refs.Reset()
	clear(d.used)
	d.needKey = true
}

// abort drops the picture being decoded.
func (d *Decoder) abort() {
	if d.begun {
		// The driver is left as it was before the picture.
		dl.Call(d.d.va.endPicture, d.dpy(), uintptr(d.context))
	}
	if d.cur != nil && d.cur.ID >= 0 {
		d.used[d.cur.ID] = false
	}
	d.cur, d.begun = nil, false
}

// Decode decodes a packet. See ggvd.Decoder.
func (d *Decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	var done *avc.Picture
	var doneSPS *avc.SPS
	finish := func() error {
		pic, sps, err := d.finish()
		if pic != nil {
			// A packet of two pictures gives the second.
			if done != nil && !done.Ref {
				d.used[done.ID] = false
			}
			done, doneSPS = pic, sps
		}
		return err
	}
	for unit := range h264.Units(packet.Data) {
		switch h264.Type(unit) {
		case h264.SPS:
			// A set that cannot be read is as one that did not come:
			// the slices that need it say so.
			if s, err := avc.ParseSPS(unit); err == nil {
				d.sets.PutSPS(s)
			} else if errors.Is(err, avc.ErrUnsupported) {
				return nil, fmt.Errorf("vaapi: %w: %w", ggvd.ErrUnsupported, err)
			}
		case h264.PPS:
			if p, err := avc.ParsePPS(unit); err == nil {
				d.sets.PutPPS(p)
			} else if errors.Is(err, avc.ErrUnsupported) {
				return nil, fmt.Errorf("vaapi: %w: %w", ggvd.ErrUnsupported, err)
			}
		case h264.Slice, h264.IDR:
			if err := d.slice(unit, finish); err != nil {
				if errors.Is(err, ggvd.ErrUnsupported) {
					d.lose()
					return nil, err
				}
				d.lose()
			}
		}
	}
	if err := finish(); err != nil {
		d.lose()
	}
	if done == nil {
		if d.needKey {
			return nil, fmt.Errorf("vaapi: %w", ggvd.ErrKeyFrameNeeded)
		}
		return nil, nil
	}
	frame, err := d.output(done, doneSPS)
	if !done.Ref {
		d.used[done.ID] = false
	}
	if errors.Is(err, errAllLent) {
		// The picture is decoded, and those after it may refer to it.
		return nil, err
	}
	if err != nil {
		d.lose()
		return nil, err
	}
	frame.PTS = packet.PTS
	return frame, nil
}

// slice gives a slice to the driver, as the first of a new picture or
// one more of the picture begun. An error means the picture is lost.
func (d *Decoder) slice(unit []byte, finish func() error) error {
	h, sps, pps, err := avc.ParseSliceHeader(unit, &d.sets)
	if errors.Is(err, avc.ErrUnsupported) {
		return fmt.Errorf("vaapi: %w: %w", ggvd.ErrUnsupported, err)
	}
	if err != nil {
		return err
	}
	if h.RedundantPic > 0 {
		return nil
	}
	if d.needKey && !h.IDR() {
		return nil
	}
	if h.Type == avc.SliceB {
		return fmt.Errorf("vaapi: %w: B slices", ggvd.ErrUnsupported)
	}
	first := d.cur == nil || h.FirstMb == 0 || h.FrameNum != d.last.FrameNum || h.PPSID != d.last.PPSID || h.IDR() != d.last.IDR()
	if first {
		if err := finish(); err != nil {
			return err
		}
		if h.FirstMb != 0 {
			return errors.New("vaapi: the first slice of a picture is missing")
		}
		if h.IDR() {
			// A stream begins anew with a key frame, of whatever
			// size.
			d.refs.Reset()
			clear(d.used)
			if err := d.configure(sps); err != nil {
				return err
			}
			d.needKey = false
		} else if d.sps == nil || sps.WidthMbs != d.sps.WidthMbs || sps.HeightMbs != d.sps.HeightMbs || sps.ProfileIDC != d.sps.ProfileIDC {
			return errors.New("vaapi: the sequence changed without a key frame")
		}
		cur, gap, err := d.refs.Start(h, sps)
		if err != nil {
			return err
		}
		if gap && !sps.GapsInFrameNumAllowed {
			return errors.New("vaapi: frames are missing")
		}
		if cur.ID, err = d.surface(); err != nil {
			return err
		}
		d.cur, d.curSPS = cur, sps
		if err := d.begin(h, sps, pps); err != nil {
			return err
		}
	}
	d.last = h

	param := &sliceParamH264{
		dataSize: uint32(len(unit)), dataBitOffset: uint16(h.DataBitOffset), firstMb: uint16(h.FirstMb),
		sliceType: h.Type, cabacInitIDC: h.CABACInitIDC, qpDelta: h.QPDelta,
		disableDeblocking: h.DisableDeblocking, alphaC0OffsetDiv2: h.AlphaOffsetDiv2, betaOffsetDiv2: h.BetaOffsetDiv2,
	}
	for i := range param.list0 {
		param.list0[i] = pictureH264{pictureID: invalidID, flags: picInvalid}
		param.list1[i] = param.list0[i]
	}
	if h.Type == avc.SliceP {
		list, err := d.refs.List0(h, sps)
		if err != nil {
			return err
		}
		param.numRefIdxL0Minus1 = h.NumRefIdx[0] - 1
		for i, p := range list {
			if p != nil {
				param.list0[i] = d.picture(p)
			}
		}
		if h.HasWeights {
			param.lumaLog2Denom, param.chromaLog2Denom = h.LumaLog2Denom, h.ChromaLog2Denom
			param.lumaWeightL0Flag, param.chromaWeightL0Flag = 1, 1
			for i, w := range h.Weights[0] {
				param.lumaWeightL0[i], param.lumaOffsetL0[i] = w.LumaWeight, w.LumaOffset
				param.chromaWeightL0[i], param.chromaOffsetL0[i] = w.ChromaWeight, w.ChromaOffset
			}
		}
	}
	v := d.d.va
	var buffers [2]uint32
	if err := d.d.check("vaCreateBuffer", dl.Call(v.createBuffer, d.dpy(), uintptr(d.context), bufSliceParam, unsafe.Sizeof(*param), 1, uintptr(unsafe.Pointer(param)), uintptr(unsafe.Pointer(&buffers[0])))); err != nil {
		return err
	}
	defer dl.Call(v.destroyBuffer, d.dpy(), uintptr(buffers[0]))
	if err := d.d.check("vaCreateBuffer", dl.Call(v.createBuffer, d.dpy(), uintptr(d.context), bufSliceData, uintptr(len(unit)), 1, uintptr(unsafe.Pointer(&unit[0])), uintptr(unsafe.Pointer(&buffers[1])))); err != nil {
		return err
	}
	defer dl.Call(v.destroyBuffer, d.dpy(), uintptr(buffers[1]))
	return d.d.check("vaRenderPicture", dl.Call(v.renderPicture, d.dpy(), uintptr(d.context), uintptr(unsafe.Pointer(&buffers[0])), 2))
}

// picture describes a picture to the driver.
func (d *Decoder) picture(p *avc.Picture) pictureH264 {
	out := pictureH264{pictureID: d.surfaces[p.ID], frameIdx: p.FrameNum, topFieldOrderCnt: p.TopPOC, bottomFieldOrderCnt: p.BottomPOC}
	switch {
	case p.LongTerm:
		out.flags, out.frameIdx = picLongTerm, uint32(p.LongTermIdx)
	case p.Ref:
		out.flags = picShortTerm
	}
	return out
}

// begin begins the picture with the driver: what its sequence and its
// picture parameters say, and its scaling lists.
func (d *Decoder) begin(h *avc.SliceHeader, sps *avc.SPS, pps *avc.PPS) error {
	v := d.d.va
	pic := &picParamH264{
		curr:             d.picture(d.cur),
		widthMbsMinus1:   uint16(sps.WidthMbs - 1),
		heightMbsMinus1:  uint16(sps.HeightMbs - 1),
		numRefFrames:     sps.MaxNumRefFrames,
		picInitQPMinus26: pps.PicInitQP, picInitQSMinus26: pps.PicInitQS,
		chromaQPIndexOffset: pps.ChromaQPIndexOffset, secondChromaQPOffset: pps.SecondChromaQPIndexOffset,
		frameNum: uint16(h.FrameNum),
	}
	for i := range pic.refs {
		pic.refs[i] = pictureH264{pictureID: invalidID, flags: picInvalid}
	}
	for i, p := range d.refs.Pictures() {
		if i < len(pic.refs) {
			pic.refs[i] = d.picture(p)
		}
	}
	bit := func(b bool, at uint) uint32 {
		if b {
			return 1 << at
		}
		return 0
	}
	// 4:2:0, whole frames.
	pic.seqFields = 1 | bit(sps.GapsInFrameNumAllowed, 3) | 1<<4 | bit(sps.Direct8x8Inference, 6) | bit(sps.LevelIDC >= 31, 7) |
		uint32(sps.Log2MaxFrameNum-4)<<8 | uint32(sps.POCType)<<12 | bit(sps.DeltaPicOrderAlwaysZero, 18)
	if sps.POCType == 0 {
		pic.seqFields |= uint32(sps.Log2MaxPOCLsb-4) << 14
	}
	pic.picFields = bit(pps.CABAC, 0) | bit(pps.WeightedPred, 1) | uint32(pps.WeightedBipredIDC)<<2 | bit(pps.Transform8x8Mode, 4) |
		bit(pps.ConstrainedIntraPred, 6) | bit(pps.BottomFieldPicOrderPresent, 7) | bit(pps.DeblockingFilterControl, 8) |
		bit(pps.RedundantPicCntPresent, 9) | bit(h.RefIDC != 0, 10)
	scaling := pps.Scaling(sps)
	iq := &iqMatrixH264{list4: scaling.L4, list8: scaling.L8}

	var buffers [2]uint32
	if err := d.d.check("vaCreateBuffer", dl.Call(v.createBuffer, d.dpy(), uintptr(d.context), bufPicParam, unsafe.Sizeof(*pic), 1, uintptr(unsafe.Pointer(pic)), uintptr(unsafe.Pointer(&buffers[0])))); err != nil {
		return err
	}
	defer dl.Call(v.destroyBuffer, d.dpy(), uintptr(buffers[0]))
	if err := d.d.check("vaCreateBuffer", dl.Call(v.createBuffer, d.dpy(), uintptr(d.context), bufIQMatrix, unsafe.Sizeof(*iq), 1, uintptr(unsafe.Pointer(iq)), uintptr(unsafe.Pointer(&buffers[1])))); err != nil {
		return err
	}
	defer dl.Call(v.destroyBuffer, d.dpy(), uintptr(buffers[1]))
	if err := d.d.check("vaBeginPicture", dl.Call(v.beginPicture, d.dpy(), uintptr(d.context), uintptr(d.surfaces[d.cur.ID]))); err != nil {
		return err
	}
	d.begun = true
	return d.d.check("vaRenderPicture", dl.Call(v.renderPicture, d.dpy(), uintptr(d.context), uintptr(unsafe.Pointer(&buffers[0])), 2))
}

// finish ends the picture being decoded, if there is one, and returns
// it once the GPU has decoded it.
func (d *Decoder) finish() (*avc.Picture, *avc.SPS, error) {
	if d.cur == nil {
		return nil, nil, nil
	}
	v, cur, sps := d.d.va, d.cur, d.curSPS
	d.begun = false
	if err := d.d.check("vaEndPicture", dl.Call(v.endPicture, d.dpy(), uintptr(d.context))); err != nil {
		d.abort()
		return nil, nil, err
	}
	if err := d.d.check("vaSyncSurface", dl.Call(v.syncSurface, d.dpy(), uintptr(d.surfaces[cur.ID]))); err != nil {
		d.abort()
		return nil, nil, err
	}
	d.cur = nil
	dropped, err := d.refs.Finish(d.last, sps, cur)
	for _, p := range dropped {
		d.used[p.ID] = false
	}
	if err != nil {
		d.used[cur.ID] = false
		return nil, nil, err
	}
	return cur, sps, nil
}

// output gives a decoded picture as a frame: in GPU memory when that
// was asked for and the device does it, and else copied to CPU memory.
func (d *Decoder) output(p *avc.Picture, sps *avc.SPS) (*ggvd.Frame, error) {
	v := d.d.va
	if d.o.DMABuf && !d.noExport {
		f, err := d.export(p, sps)
		if err == nil || errors.Is(err, errAllLent) {
			return f, err
		}
		d.noExport = true
		d.closeExporter()
	}
	var img image
	if err := d.d.check("vaDeriveImage", dl.Call(v.deriveImage, d.dpy(), uintptr(d.surfaces[p.ID]), uintptr(unsafe.Pointer(&img)))); err != nil {
		return nil, err
	}
	defer dl.Call(v.destroyImage, d.dpy(), uintptr(img.id))
	var mem unsafe.Pointer
	if err := d.d.check("vaMapBuffer", dl.Call(v.mapBuffer, d.dpy(), uintptr(img.buf), uintptr(unsafe.Pointer(&mem)))); err != nil {
		return nil, err
	}
	defer dl.Call(v.unmapBuffer, d.dpy(), uintptr(img.buf))

	w, h := sps.Width(), sps.Height()
	// The part of the surface that is shown: chroma has a sample for
	// two of luma each way, so an odd offset is rounded down.
	x0, y0 := sps.CropLeft&^1, sps.CropTop&^1
	cw, ch := (w+1)/2, (h+1)/2
	pitchY, pitchC := int(img.pitches[0]), int(img.pitches[1])
	endY := int(img.offsets[0]) + pitchY*(y0+h-1) + x0 + w
	endC := int(img.offsets[1]) + pitchC*(y0/2+ch-1) + x0 + 2*cw
	if img.numPlanes < 2 || img.format[0] != 'N' || img.format[1] != 'V' || img.format[2] != '1' || img.format[3] != '2' || endY > int(img.dataSize) || endC > int(img.dataSize) {
		return nil, fmt.Errorf("vaapi: a decoded surface of %d planes and %d bytes for %dx%d", img.numPlanes, img.dataSize, w, h)
	}
	data := unsafe.Slice((*byte)(mem), img.dataSize)
	f := d.pool.Get(ggvd.FormatNV12, w, h)
	f.Color = ggvd.Color{Matrix: ggvd.MatrixBT709}
	if sps.HasColor {
		f.Color.FullRange = sps.FullRange
		// BT.601, in its two spellings.
		if sps.Matrix == 5 || sps.Matrix == 6 {
			f.Color.Matrix = ggvd.MatrixBT601
		}
	}
	luma, chroma := f.Planes[0], f.Planes[1]
	for y := range h {
		copy(luma.Data[y*luma.Stride:][:w], data[int(img.offsets[0])+pitchY*(y0+y)+x0:])
	}
	for y := range ch {
		copy(chroma.Data[y*chroma.Stride:][:2*cw], data[int(img.offsets[1])+pitchC*(y0/2+y)+x0:])
	}
	return f, nil
}

// Close ends the decoder. Frames it lent stay good.
func (d *Decoder) Close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	runtime.SetFinalizer(d, nil)
	d.abort()
	d.unconfigure()
	d.d.close()
	return nil
}
