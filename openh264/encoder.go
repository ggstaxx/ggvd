package openh264

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// Profile is the set of coding tools an encoder may use.
type Profile uint8

const (
	// ConstrainedBaseline is what every decoder reads, and what calls
	// agree on when they agree on nothing else. It is the zero value.
	ConstrainedBaseline Profile = iota
	// High spends fewer bits for the same picture, and more of the
	// processor.
	High
)

// EncoderOptions are the settings of an encoder that are this library's
// own.
type EncoderOptions struct {
	// Library is the path of the library to load. Empty looks for it
	// under the names systems install it by, after the path in the
	// environment variable EnvLibrary. A process loads one library.
	Library string
	Profile Profile
	// Threads is the number of threads to code with, each a slice of
	// its own. Zero takes one for 720p and below, and up to four above.
	Threads int
	// SkipFrames lets the encoder leave a frame out when it has spent
	// more bits than the bitrate allows. Encode then returns a packet
	// without data.
	SkipFrames bool
	// KeepDebt has the encoder never force a key frame by itself. It
	// does, once in ten seconds at most, when a burst of costly frames
	// has left the rate control of the library paying back for seconds
	// with pictures far worse than the bitrate gives. That key frame
	// forgives the debt, so the stream is above its bitrate for those
	// seconds.
	KeepDebt bool
}

// Encoder is an OpenH264 encoder. It implements ggvd.Encoder.
//
// The stream says that its luma and chroma are BT.709 in the range of
// video, which is what frames of red, green and blue are converted to. An
// I420 frame is coded as it is.
type Encoder struct {
	lib    *lib
	obj    unsafe.Pointer
	cfg    ggvd.EncoderConfig
	closed bool
	// recovery asks for a key frame after a burst, when it is not nil.
	recovery *recovery

	// bitrate is a bitrate to change to before the next frame, or zero.
	bitrate atomic.Int64
	// key says that the next frame is to be a key frame.
	key atomic.Bool

	i420 *ggvd.Frame
	// pic and info are the SSourcePicture and SFrameBSInfo of a call.
	pic, info []byte
	out       []byte
}

var _ ggvd.Encoder = (*Encoder)(nil)

// NewEncoder makes an encoder. The width and height are even. The error
// wraps ggvd.ErrUnavailable when the library is not there.
func NewEncoder(cfg ggvd.EncoderConfig, o EncoderOptions) (*Encoder, error) {
	if cfg.Codec != ggvd.H264 {
		return nil, fmt.Errorf("openh264: %w: it codes H.264 alone", ggvd.ErrUnavailable)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width%2 != 0 || cfg.Height%2 != 0 {
		return nil, fmt.Errorf("openh264: the size %dx%d is not even", cfg.Width, cfg.Height)
	}
	if cfg.FrameRate <= 0 {
		cfg.FrameRate = 30
	}
	if cfg.Bitrate <= 0 {
		cfg.Bitrate = ggvd.DefaultBitrate(cfg.Width, cfg.Height, cfg.FrameRate)
	}
	l, err := load(o.Library)
	if err != nil {
		return nil, err
	}
	e := &Encoder{lib: l, cfg: cfg, pic: make([]byte, sourcePictureSize), info: make([]byte, frameInfoSize)}
	if !o.KeepDebt {
		e.recovery = &recovery{}
	}
	if r := dl.Call(l.createEncoder, uintptr(unsafe.Pointer(&e.obj))); int32(r) != 0 || e.obj == nil {
		return nil, fmt.Errorf("openh264: WelsCreateSVCEncoder failed with %d", int32(r))
	}
	quiet := int32(0)
	method(e.obj, encSetOption, encOptionTraceLevel, uintptr(unsafe.Pointer(&quiet)))

	p := make([]byte, encParamSize)
	if r := method(e.obj, encGetDefaultParams, uintptr(unsafe.Pointer(&p[0]))); int32(r) != 0 {
		e.destroy()
		return nil, fmt.Errorf("openh264: GetDefaultParams failed with %d", int32(r))
	}
	threads := o.Threads
	if threads <= 0 {
		threads = 1
		if cfg.Width*cfg.Height > 1280*720 {
			threads = min(4, max(1, runtime.NumCPU()/2))
		}
	}
	// The library searches a screen for what scrolled and what stayed,
	// which spends far fewer bits and about three times the processor:
	// more than a frame lasts, above 720p at 30 frames a second.
	usage := int32(usageCamera)
	if cfg.Content == ggvd.ContentScreen && cfg.Width*cfg.Height*cfg.FrameRate <= 1280*720*30 {
		usage = usageScreen
	}
	put32(p, epUsageType, usage)
	put32(p, epPicWidth, int32(cfg.Width))
	put32(p, epPicHeight, int32(cfg.Height))
	put32(p, epTargetBitrate, int32(cfg.Bitrate))
	put32(p, epRCMode, rcBitrate)
	putF32(p, epMaxFrameRate, float32(cfg.FrameRate))
	put32(p, epTemporalLayers, 1)
	put32(p, epSpatialLayers, 1)
	put32(p, epIntraPeriod, int32(cfg.KeyInterval))
	put32(p, epSpsPpsID, 0)
	putBool(p, epPrefixNal, false)
	putBool(p, epFrameSkip, o.SkipFrames)
	put32(p, epMaxBitrate, 0)
	putBool(p, epLongTermRef, false)
	*(*uint16)(unsafe.Pointer(&p[epThreads])) = uint16(threads)
	putBool(p, epDenoise, false)
	put32(p, epEntropyCoding, 0)
	layer := p[epLayer0:]
	put32(layer, slWidth, int32(cfg.Width))
	put32(layer, slHeight, int32(cfg.Height))
	putF32(layer, slFrameRate, float32(cfg.FrameRate))
	put32(layer, slBitrate, int32(cfg.Bitrate))
	put32(layer, slMaxBitrate, 0)
	put32(layer, slProfile, profileBaseline)
	if o.Profile == High {
		put32(layer, slProfile, profileHigh)
		put32(p, epEntropyCoding, 1)
	}
	put32(layer, slSliceMode, sliceSingle)
	if threads > 1 {
		put32(layer, slSliceMode, sliceFixed)
		put32(layer, slSliceNum, int32(threads))
	}
	putBool(layer, slSignalPresent, true)
	layer[slVideoFormat] = videoFormatUndefined
	putBool(layer, slFullRange, false)
	putBool(layer, slColorDescr, true)
	layer[slPrimaries], layer[slTransfer], layer[slMatrix] = colorBT709, colorBT709, colorBT709

	if r := method(e.obj, encInitializeExt, uintptr(unsafe.Pointer(&p[0]))); int32(r) != 0 {
		e.destroy()
		return nil, fmt.Errorf("openh264: the encoder refused %dx%d at %d frames and %d bits a second (%d)", cfg.Width, cfg.Height, cfg.FrameRate, cfg.Bitrate, int32(r))
	}
	runtime.SetFinalizer(e, func(e *Encoder) { e.Close() })
	return e, nil
}

func (e *Encoder) destroy() {
	if e.obj != nil {
		dl.Call(e.lib.destroyEncoder, uintptr(e.obj))
		e.obj = nil
	}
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
		return ggvd.Packet{}, fmt.Errorf("openh264: a frame of %dx%d for an encoder of %dx%d", frame.Width, frame.Height, e.cfg.Width, e.cfg.Height)
	}
	if !frame.InMemory() {
		return ggvd.Packet{}, errors.New("openh264: the frame is not in CPU memory")
	}
	src := frame
	if frame.Format != ggvd.FormatI420 || frame.Planes[1].Stride != frame.Planes[2].Stride {
		if e.i420 == nil {
			e.i420 = ggvd.NewFrame(ggvd.FormatI420, e.cfg.Width, e.cfg.Height)
		}
		e.i420.Color = ggvd.Color{}
		if err := ggvd.Convert(e.i420, frame); err != nil {
			return ggvd.Packet{}, err
		}
		src = e.i420
	}

	if bps := e.bitrate.Swap(0); bps > 0 {
		// An SBitrateInfo: the layer, four for all of them, and the
		// bitrate.
		info := [2]int32{4, int32(bps)}
		if r := method(e.obj, encSetOption, encOptionBitrate, uintptr(unsafe.Pointer(&info))); int32(r) != 0 {
			return ggvd.Packet{}, fmt.Errorf("openh264: the encoder refused %d bits a second (%d)", bps, int32(r))
		}
		e.cfg.Bitrate = int(bps)
	}
	if e.key.Swap(false) {
		method(e.obj, encForceIntraFrame, 1)
	}

	pic := e.pic
	clear(pic)
	put32(pic, spColorFormat, formatI420)
	for i := range 3 {
		put32(pic, spStride+4*i, int32(src.Planes[i].Stride))
		putPtr(pic, spData+8*i, &src.Planes[i].Data[0])
	}
	put32(pic, spWidth, int32(e.cfg.Width))
	put32(pic, spHeight, int32(e.cfg.Height))
	*(*int64)(unsafe.Pointer(&pic[spTimeStamp])) = frame.PTS.Milliseconds()
	clear(e.info[:fiLayers])
	r := method(e.obj, encEncodeFrame, uintptr(unsafe.Pointer(&pic[0])), uintptr(unsafe.Pointer(&e.info[0])))
	runtime.KeepAlive(src)
	if int32(r) != 0 {
		return ggvd.Packet{}, fmt.Errorf("openh264: EncodeFrame failed with %d", int32(r))
	}

	layers := int(get32(e.info, fiLayerNum))
	if layers < 0 || layers > maxLayers {
		return ggvd.Packet{}, fmt.Errorf("openh264: a frame of %d layers", layers)
	}
	size := int(e.lib.layerSize)
	frameType := get32(e.info, fiLayers+maxLayers*size)
	pkt := ggvd.Packet{PTS: frame.PTS, Key: frameType == frameIDR}
	e.out = e.out[:0]
	if frameType == frameSkip {
		return pkt, nil
	}
	for i := range layers {
		layer := e.info[fiLayers+i*size:]
		count := int(get32(layer, liNalCount))
		lengths := getPtr(layer, liNalLengths)
		buf := getPtr(layer, liBuf)
		if count <= 0 || lengths == nil || buf == nil {
			continue
		}
		total := 0
		for _, n := range unsafe.Slice((*int32)(lengths), count) {
			total += int(n)
		}
		e.out = append(e.out, unsafe.Slice((*byte)(buf), total)...)
	}
	pkt.Data = e.out
	if e.recovery != nil && e.recovery.note(len(pkt.Data), pkt.Key, e.cfg.Bitrate, e.cfg.FrameRate) {
		e.key.Store(true)
	}
	return pkt, nil
}

// SetBitrate changes the bitrate from the next frame on.
func (e *Encoder) SetBitrate(bitsPerSecond int) error {
	if bitsPerSecond <= 0 {
		return fmt.Errorf("openh264: a bitrate of %d", bitsPerSecond)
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
	if e.obj != nil {
		method(e.obj, encUninitialize)
	}
	e.destroy()
	return nil
}
