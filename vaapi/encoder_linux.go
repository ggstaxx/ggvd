//go:build linux

package vaapi

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// Encoder is a VA-API H.264 encoder. It implements ggvd.Encoder.
//
// The stream says that its luma and chroma are BT.709 in the range of
// video, which is what frames of red, green and blue are converted to,
// and that no picture is out of order, so that a decoder shows each as
// soon as it has it.
type Encoder struct {
	d      *display
	o      EncoderOptions
	cfg    ggvd.EncoderConfig
	stream stream
	closed bool

	config, context uint32
	// input is the surface a frame is copied to, and recon the two the
	// driver keeps the coded pictures in: the one being coded, and the
	// one before it, which it refers to.
	input   uint32
	recon   [2]uint32
	coded   uint32
	packed  bool
	rcMode  uint32
	headers []byte

	bitrate atomic.Int64
	key     atomic.Bool

	// count is the number of frames coded, frameNum that of frames
	// since the last key frame, and idr the number of key frames.
	count, frameNum, idr int
	// rateChanged says that the driver is to be told the bitrate again.
	rateChanged bool

	// proc converts on the GPU, when it is not nil.
	proc *processor
	nv12 ggvd.Frame
	out  []byte
}

var _ ggvd.Encoder = (*Encoder)(nil)

// NewEncoder makes an encoder on the first device that has one. The
// width and height are even. The error wraps ggvd.ErrUnavailable when no
// device encodes H.264 at a bitrate.
func NewEncoder(cfg ggvd.EncoderConfig, o EncoderOptions) (*Encoder, error) {
	if cfg.Codec != ggvd.H264 {
		return nil, fmt.Errorf("vaapi: %w: this package codes H.264 alone", ggvd.ErrUnavailable)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width%2 != 0 || cfg.Height%2 != 0 {
		return nil, fmt.Errorf("vaapi: the size %dx%d is not even", cfg.Width, cfg.Height)
	}
	if cfg.FrameRate <= 0 {
		cfg.FrameRate = 30
	}
	if cfg.Bitrate <= 0 {
		cfg.Bitrate = ggvd.DefaultBitrate(cfg.Width, cfg.Height, cfg.FrameRate)
	}
	v, err := load()
	if err != nil {
		return nil, err
	}
	errs := []error{fmt.Errorf("vaapi: %w: no device encodes H.264", ggvd.ErrUnavailable)}
	for _, node := range renderNodes(o.Device) {
		d, err := openDisplay(v, node)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		e := &Encoder{d: d, o: o, cfg: cfg, config: invalidID, context: invalidID, input: invalidID, coded: invalidID, recon: [2]uint32{invalidID, invalidID}}
		e.stream = stream{
			profile: o.Profile, level: levelFor(cfg.Width, cfg.Height, cfg.FrameRate),
			width: cfg.Width, height: cfg.Height, frameRate: cfg.FrameRate, log2MaxFrameNum: 8,
		}
		if err := e.open(); err != nil {
			e.destroy()
			errs = append(errs, fmt.Errorf("%s: %w", node, err))
			continue
		}
		runtime.SetFinalizer(e, func(e *Encoder) { e.Close() })
		return e, nil
	}
	return nil, errors.Join(errs...)
}

func (e *Encoder) dpy() uintptr { return uintptr(e.d.dpy) }

// open makes the config, the surfaces and the context.
func (e *Encoder) open() error {
	v := e.d.va
	profile := uint32(profileH264ConstrainedBaseline)
	switch e.stream.profile {
	case Main:
		profile = profileH264Main
	case High:
		profile = profileH264High
	}
	n := int32(dl.Call(v.maxNumEntrypoints, e.dpy()))
	entrypoints := make([]int32, max(n, 16))
	if err := e.d.check("vaQueryConfigEntrypoints", dl.Call(v.queryConfigEntrypoints, e.dpy(), uintptr(profile), uintptr(unsafe.Pointer(&entrypoints[0])), uintptr(unsafe.Pointer(&n)))); err != nil {
		return fmt.Errorf("%w: %w", ggvd.ErrUnavailable, err)
	}
	// The entry point that holds a bitrate: the full encoder before the
	// low power one, which on Intel needs firmware a system may lack.
	var entrypoint uint32
	var attribs [3]configAttrib
	for _, want := range []uint32{entrypointEncSlice, entrypointEncSliceLP} {
		found := false
		for _, have := range entrypoints[:n] {
			found = found || uint32(have) == want
		}
		if !found {
			continue
		}
		attribs = [3]configAttrib{{typ: attribRTFormat}, {typ: attribRateControl}, {typ: attribEncPackedHeaders}}
		if err := e.d.check("vaGetConfigAttributes", dl.Call(v.getConfigAttributes, e.dpy(), uintptr(profile), uintptr(want), uintptr(unsafe.Pointer(&attribs[0])), 3)); err != nil {
			continue
		}
		if attribs[0].value&rtFormatYUV420 == 0 || attribs[1].value == attribNotSupported {
			continue
		}
		if attribs[1].value&rcCBR != 0 {
			entrypoint, e.rcMode = want, rcCBR
			break
		}
		if attribs[1].value&rcVBR != 0 {
			entrypoint, e.rcMode = want, rcVBR
			break
		}
	}
	if entrypoint == 0 {
		return fmt.Errorf("%w: the device has no H.264 encoder that holds a bitrate", ggvd.ErrUnavailable)
	}
	set := []configAttrib{{attribRTFormat, rtFormatYUV420}, {attribRateControl, e.rcMode}}
	if p := attribs[2].value; p != attribNotSupported && p&packedSequence != 0 && p&packedPicture != 0 {
		e.packed = true
		set = append(set, configAttrib{attribEncPackedHeaders, packedSequence | packedPicture})
	}
	if err := e.d.check("vaCreateConfig", dl.Call(v.createConfig, e.dpy(), uintptr(profile), uintptr(entrypoint), uintptr(unsafe.Pointer(&set[0])), uintptr(len(set)), uintptr(unsafe.Pointer(&e.config)))); err != nil {
		return err
	}

	// Surfaces are whole macroblocks.
	w, h := uintptr(16*e.stream.mbWidth()), uintptr(16*e.stream.mbHeight())
	format := surfaceAttrib{typ: surfacePixelFmt, flags: surfaceSettable, valueType: genericTypeInt, value: fourccNV12}
	surfaces := [3]uint32{}
	if err := e.d.check("vaCreateSurfaces", dl.Call(v.createSurfaces, e.dpy(), rtFormatYUV420, w, h, uintptr(unsafe.Pointer(&surfaces[0])), 3, uintptr(unsafe.Pointer(&format)), 1)); err != nil {
		return err
	}
	e.input, e.recon = surfaces[0], [2]uint32{surfaces[1], surfaces[2]}
	if err := e.d.check("vaCreateContext", dl.Call(v.createContext, e.dpy(), uintptr(e.config), w, h, progressive, uintptr(unsafe.Pointer(&surfaces[0])), 3, uintptr(unsafe.Pointer(&e.context)))); err != nil {
		return err
	}
	// A coded picture is never larger than its pixels.
	size := w*h*3/2 + 4096
	if err := e.d.check("vaCreateBuffer", dl.Call(v.createBuffer, e.dpy(), uintptr(e.context), bufCoded, size, 1, 0, uintptr(unsafe.Pointer(&e.coded)))); err != nil {
		return err
	}
	e.headers = append(e.stream.sps(), e.stream.pps()...)
	// Without a video processor the pixels are converted here.
	if !e.o.ConvertOnCPU {
		e.openProcessor()
	}
	return nil
}

func (e *Encoder) destroy() {
	v := e.d.va
	e.closeProcessor()
	if e.coded != invalidID {
		dl.Call(v.destroyBuffer, e.dpy(), uintptr(e.coded))
	}
	if e.context != invalidID {
		dl.Call(v.destroyContext, e.dpy(), uintptr(e.context))
	}
	if e.input != invalidID {
		surfaces := [3]uint32{e.input, e.recon[0], e.recon[1]}
		dl.Call(v.destroySurfaces, e.dpy(), uintptr(unsafe.Pointer(&surfaces[0])), 3)
	}
	if e.config != invalidID {
		dl.Call(v.destroyConfig, e.dpy(), uintptr(e.config))
	}
	e.d.close()
}

// upload copies a frame to the input surface, as NV12.
func (e *Encoder) upload(frame *ggvd.Frame) error {
	v := e.d.va
	if e.proc != nil && frame.Format.IsRGB() {
		err := e.process(frame)
		if err == nil {
			return nil
		}
		// A processor that fails once is not asked again.
		e.closeProcessor()
		if !frame.InMemory() {
			return err
		}
	}
	if !frame.InMemory() {
		return errors.New("vaapi: a frame that is in GPU memory alone needs a device with a video processor, and a format of red, green and blue")
	}
	var img image
	if err := e.d.check("vaDeriveImage", dl.Call(v.deriveImage, e.dpy(), uintptr(e.input), uintptr(unsafe.Pointer(&img)))); err != nil {
		return err
	}
	defer dl.Call(v.destroyImage, e.dpy(), uintptr(img.id))
	if img.numPlanes < 2 {
		return fmt.Errorf("vaapi: the surface has %d planes", img.numPlanes)
	}
	var mem unsafe.Pointer
	if err := e.d.check("vaMapBuffer", dl.Call(v.mapBuffer, e.dpy(), uintptr(img.buf), uintptr(unsafe.Pointer(&mem)))); err != nil {
		return err
	}
	defer dl.Call(v.unmapBuffer, e.dpy(), uintptr(img.buf))
	data := unsafe.Slice((*byte)(mem), img.dataSize)
	e.nv12 = ggvd.Frame{Format: ggvd.FormatNV12, Width: e.cfg.Width, Height: e.cfg.Height}
	e.nv12.Planes[0] = ggvd.Plane{Data: data[img.offsets[0]:], Stride: int(img.pitches[0])}
	e.nv12.Planes[1] = ggvd.Plane{Data: data[img.offsets[1]:], Stride: int(img.pitches[1])}
	err := ggvd.Convert(&e.nv12, frame)
	if err == nil {
		e.pad(img)
	}
	e.nv12 = ggvd.Frame{}
	return err
}

// pad repeats the last row and column of the picture into the part of
// the surface beyond it, which is coded and cropped away: what it holds
// costs bits.
func (e *Encoder) pad(img image) {
	w, h := e.cfg.Width, e.cfg.Height
	sw, sh := 16*e.stream.mbWidth(), 16*e.stream.mbHeight()
	if sw == w && sh == h {
		return
	}
	y, c := e.nv12.Planes[0], e.nv12.Planes[1]
	for row := range h {
		line := y.Data[row*y.Stride:][:sw]
		for x := w; x < sw; x++ {
			line[x] = line[w-1]
		}
	}
	for row := h; row < sh; row++ {
		copy(y.Data[row*y.Stride:][:sw], y.Data[(h-1)*y.Stride:][:sw])
	}
	for row := range h / 2 {
		line := c.Data[row*c.Stride:][:sw]
		for x := w; x < sw; x += 2 {
			line[x], line[x+1] = line[w-2], line[w-1]
		}
	}
	for row := h / 2; row < sh/2; row++ {
		copy(c.Data[row*c.Stride:][:sw], c.Data[(h/2-1)*c.Stride:][:sw])
	}
}

// buffer makes a parameter buffer of the context from p, a pointer to a
// structure of size bytes.
func (e *Encoder) buffer(typ uintptr, size uintptr, p unsafe.Pointer) (uint32, error) {
	return e.bufferIn(e.context, typ, size, p)
}

func (e *Encoder) bufferIn(context uint32, typ uintptr, size uintptr, p unsafe.Pointer) (uint32, error) {
	var id uint32
	err := e.d.check("vaCreateBuffer", dl.Call(e.d.va.createBuffer, e.dpy(), uintptr(context), typ, size, 1, uintptr(p), uintptr(unsafe.Pointer(&id))))
	return id, err
}

// Encode codes a frame. See ggvd.Encoder.
func (e *Encoder) Encode(frame *ggvd.Frame) (ggvd.Packet, error) {
	if e.closed {
		return ggvd.Packet{}, ggvd.ErrClosed
	}
	if err := frame.Check(); err != nil {
		return ggvd.Packet{}, err
	}
	if frame.Width != e.cfg.Width || frame.Height != e.cfg.Height {
		return ggvd.Packet{}, fmt.Errorf("vaapi: a frame of %dx%d for an encoder of %dx%d", frame.Width, frame.Height, e.cfg.Width, e.cfg.Height)
	}
	if err := e.upload(frame); err != nil {
		return ggvd.Packet{}, err
	}

	if bps := e.bitrate.Swap(0); bps > 0 && int(bps) != e.cfg.Bitrate {
		e.cfg.Bitrate = int(bps)
		e.rateChanged = true
	}
	key := e.count == 0 || e.key.Swap(false) || e.cfg.KeyInterval > 0 && e.frameNum >= e.cfg.KeyInterval
	if key {
		e.frameNum = 0
		e.idr++
	}

	v := e.d.va
	var buffers []uint32
	defer func() {
		for _, id := range buffers {
			dl.Call(v.destroyBuffer, e.dpy(), uintptr(id))
		}
	}()
	add := func(typ uintptr, size uintptr, p unsafe.Pointer) error {
		id, err := e.buffer(typ, size, p)
		if err == nil {
			buffers = append(buffers, id)
		}
		return err
	}

	var errs []error
	if key || e.rateChanged {
		seq := e.seqParam()
		errs = append(errs, add(bufSequence, unsafe.Sizeof(seq), unsafe.Pointer(&seq)))
		// The driver holds the bitrate over a second, with a buffer of
		// as much, three quarters full to begin with.
		rc := miscRateControlParam{typ: miscRateControl, bitsPerSecond: uint32(e.cfg.Bitrate), targetPercentage: 100, windowSize: 1000}
		if e.rcMode == rcVBR {
			rc.targetPercentage = 90
		}
		if !key {
			rc.rcFlags = 1 // reset
		}
		hrd := miscHRDParam{typ: miscHRD, bufferSize: uint32(e.cfg.Bitrate), initialBufferFullness: uint32(e.cfg.Bitrate) / 4 * 3}
		rate := miscFrameRateParam{typ: miscFrameRate, frameRate: uint32(e.cfg.FrameRate)}
		errs = append(errs,
			add(bufMisc, unsafe.Sizeof(rc), unsafe.Pointer(&rc)),
			add(bufMisc, unsafe.Sizeof(hrd), unsafe.Pointer(&hrd)),
			add(bufMisc, unsafe.Sizeof(rate), unsafe.Pointer(&rate)),
		)
		e.rateChanged = false
	}

	cur, ref := e.recon[e.count%2], e.recon[(e.count+1)%2]
	pic := picParam{codedBuf: e.coded, frameNum: uint16(e.frameNum % (1 << e.stream.log2MaxFrameNum)), picInitQP: 26}
	pic.currPic = pictureH264{pictureID: cur, frameIdx: uint32(pic.frameNum), topFieldOrderCnt: int32(2 * e.frameNum), bottomFieldOrderCnt: int32(2 * e.frameNum)}
	for i := range pic.referenceFrames {
		pic.referenceFrames[i] = pictureH264{pictureID: invalidID, flags: pictureInvalid}
	}
	// reference_pic_flag, and deblocking_filter_control_present_flag.
	pic.picFields = 1<<1 | 1<<9
	if key {
		pic.picFields |= 1
	} else {
		prev := e.frameNum - 1
		pic.referenceFrames[0] = pictureH264{pictureID: ref, frameIdx: uint32(prev % (1 << e.stream.log2MaxFrameNum)), flags: pictureShortTerm, topFieldOrderCnt: int32(2 * prev), bottomFieldOrderCnt: int32(2 * prev)}
	}
	if e.stream.profile.cabac() {
		pic.picFields |= 1 << 3
	}
	if e.stream.profile == High {
		pic.picFields |= 1 << 8
	}
	errs = append(errs, add(bufPicture, unsafe.Sizeof(pic), unsafe.Pointer(&pic)))

	if key && e.packed {
		param := packedHeaderParam{typ: packedTypeSeq, bitLength: uint32(8 * len(e.headers)), hasEmulationBytes: 1}
		errs = append(errs,
			add(bufPackedParam, unsafe.Sizeof(param), unsafe.Pointer(&param)),
			add(bufPackedData, uintptr(len(e.headers)), unsafe.Pointer(&e.headers[0])),
		)
	}

	slice := sliceParam{numMacroblocks: uint32(e.stream.mbWidth() * e.stream.mbHeight()), sliceType: 0, idrPicID: uint16(e.idr), directSpatialMVPred: 1}
	for i := range slice.refPicList0 {
		slice.refPicList0[i] = pictureH264{pictureID: invalidID, flags: pictureInvalid}
		slice.refPicList1[i] = pictureH264{pictureID: invalidID, flags: pictureInvalid}
	}
	if key {
		slice.sliceType = 2
	} else {
		slice.refPicList0[0] = pic.referenceFrames[0]
	}
	errs = append(errs, add(bufSlice, unsafe.Sizeof(slice), unsafe.Pointer(&slice)))
	if err := errors.Join(errs...); err != nil {
		return ggvd.Packet{}, err
	}

	if err := e.d.check("vaBeginPicture", dl.Call(v.beginPicture, e.dpy(), uintptr(e.context), uintptr(e.input))); err != nil {
		return ggvd.Packet{}, err
	}
	err := e.d.check("vaRenderPicture", dl.Call(v.renderPicture, e.dpy(), uintptr(e.context), uintptr(unsafe.Pointer(&buffers[0])), uintptr(len(buffers))))
	// A picture that was begun is ended, whatever became of it.
	if endErr := e.d.check("vaEndPicture", dl.Call(v.endPicture, e.dpy(), uintptr(e.context))); err == nil {
		err = endErr
	}
	if err == nil {
		err = e.d.check("vaSyncSurface", dl.Call(v.syncSurface, e.dpy(), uintptr(e.input)))
	}
	if err != nil {
		// The next frame starts over: this one may not be there to
		// refer to.
		e.key.Store(true)
		return ggvd.Packet{}, err
	}

	var segment *codedSegment
	if err := e.d.check("vaMapBuffer", dl.Call(v.mapBuffer, e.dpy(), uintptr(e.coded), uintptr(unsafe.Pointer(&segment)))); err != nil {
		e.key.Store(true)
		return ggvd.Packet{}, err
	}
	e.out = e.out[:0]
	bad := false
	for s := segment; s != nil; s = s.next {
		bad = bad || s.status&codedStatusErrors != 0
		e.out = append(e.out, unsafe.Slice((*byte)(s.buf), s.size)...)
	}
	dl.Call(v.unmapBuffer, e.dpy(), uintptr(e.coded))
	if bad || len(e.out) == 0 {
		e.key.Store(true)
		return ggvd.Packet{}, errors.New("vaapi: the driver coded no picture")
	}
	e.count++
	e.frameNum++
	return ggvd.Packet{Data: e.out, PTS: frame.PTS, Key: key}, nil
}

// seqParam is the sequence parameters, which say what the sequence
// parameter set of headers.go says.
func (e *Encoder) seqParam() seqParam {
	s := e.stream
	seq := seqParam{
		levelIDC: uint8(s.level), ipPeriod: 1, bitsPerSecond: uint32(e.cfg.Bitrate), maxNumRefFrames: 1,
		pictureWidthInMBs: uint16(s.mbWidth()), pictureHeightInMBs: uint16(s.mbHeight()),
		vuiPresent: 1, numUnitsInTick: 1, timeScale: uint32(2 * s.frameRate),
	}
	// Without a key frame interval the driver is told of a long one:
	// key frames are asked for one at a time.
	seq.intraPeriod = uint32(e.cfg.KeyInterval)
	if seq.intraPeriod == 0 {
		seq.intraPeriod = 1 << 30
	}
	seq.intraIDRPeriod = seq.intraPeriod
	// chroma_format_idc 1, frame_mbs_only_flag, direct_8x8_inference_flag,
	// log2_max_frame_num_minus4, pic_order_cnt_type 2.
	seq.seqFields = 1 | 1<<2 | 1<<5 | (s.log2MaxFrameNum-4)<<6 | 2<<10
	if cropRight, cropBottom := (16*s.mbWidth()-s.width)/2, (16*s.mbHeight()-s.height)/2; cropRight != 0 || cropBottom != 0 {
		seq.frameCroppingFlag = 1
		seq.cropRight, seq.cropBottom = uint32(cropRight), uint32(cropBottom)
	}
	// timing_info_present_flag, bitstream_restriction_flag, motion
	// vectors of up to 2^15, and over the edges of the picture.
	seq.vuiFields = 1<<1 | 1<<2 | 15<<3 | 15<<8 | 1<<15
	return seq
}

// SetBitrate changes the bitrate from the next frame on.
func (e *Encoder) SetBitrate(bitsPerSecond int) error {
	if bitsPerSecond <= 0 {
		return fmt.Errorf("vaapi: a bitrate of %d", bitsPerSecond)
	}
	e.bitrate.Store(int64(bitsPerSecond))
	return nil
}

// ForceKeyFrame makes the next frame a key frame.
func (e *Encoder) ForceKeyFrame() { e.key.Store(true) }

// Close frees the encoder.
func (e *Encoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	runtime.SetFinalizer(e, nil)
	e.destroy()
	return nil
}
