//go:build darwin && !ios && (amd64 || arm64)

package videotoolbox

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/apple"
)

// Encoder is an encoder of VideoToolbox.
type Encoder struct {
	cfg ggvd.EncoderConfig

	mu      sync.Mutex
	session uintptr
	id      uintptr
	closed  bool
	// buffer is where a frame that is not a buffer of the system is
	// converted to, and into is that buffer as a frame.
	buffer uintptr
	// keyProperties ask for a key frame.
	keyProperties uintptr
	frames        int
	lastPTS       int64

	bitrate  atomic.Int64
	limit    bool
	applied  int64
	forceKey atomic.Bool

	hardware bool
	name     string

	// What the callback leaves, under cb: the status of the frame,
	// and its packet in out. raw is the packet as VideoToolbox has it.
	cb      sync.Mutex
	status  int32
	dropped bool
	got     bool
	key     bool
	raw     []byte
	out     []byte
}

var _ ggvd.Encoder = (*Encoder)(nil)

// codecH264 is kCMVideoCodecType_H264, 'avc1'.
const codecH264 = 0x61766331

// encoded is called by VideoToolbox with a coded frame, on a thread of
// its own, before CompleteFrames returns.
var (
	encodedOnce sync.Once
	encodedFn   uintptr
)

func encodedCallback() uintptr {
	encodedOnce.Do(func() {
		encodedFn = purego.NewCallback(func(refcon, source, status, flags, sample uintptr) uintptr {
			if e, ok := sessions.Load(refcon); ok {
				e.(*Encoder).encoded(int32(status), uint32(flags), sample)
			}
			return 0
		})
	})
	return encodedFn
}

// NewEncoder makes an encoder. The error wraps ggvd.ErrUnavailable when
// this Mac has no encoder for the stream that is asked for.
func NewEncoder(cfg ggvd.EncoderConfig, o EncoderOptions) (*Encoder, error) {
	if err := load(); err != nil {
		return nil, fmt.Errorf("videotoolbox: %w", err)
	}
	if cfg.Codec != ggvd.H264 {
		return nil, fmt.Errorf("videotoolbox: %w: no encoder but for H.264", ggvd.ErrUnavailable)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width%2 != 0 || cfg.Height%2 != 0 {
		return nil, fmt.Errorf("videotoolbox: frames of %dx%d: the width and the height are to be even", cfg.Width, cfg.Height)
	}
	if cfg.FrameRate <= 0 {
		cfg.FrameRate = 30
	}
	if cfg.Bitrate <= 0 {
		cfg.Bitrate = ggvd.DefaultBitrate(cfg.Width, cfg.Height, cfg.FrameRate)
	}
	if o.Software && o.RequireHardware {
		return nil, errors.New("videotoolbox: an encoder both on the processor and not on it")
	}
	if o.LowLatency && specLowLatency == 0 {
		return nil, fmt.Errorf("videotoolbox: %w: this macOS has no rate control for calls: it came with 11.3", ggvd.ErrUnavailable)
	}
	e := &Encoder{cfg: cfg}
	e.id = register(e)

	spec := dictionary(specEnableHardwareEncoder, boolean(!o.Software))
	defer apple.CFRelease(spec)
	if o.RequireHardware {
		cfDictionarySetValue(spec, specRequireHardwareEncoder, cfTrue)
	}
	if o.LowLatency {
		cfDictionarySetValue(spec, specLowLatency, cfTrue)
	}
	if st := vtCompressionSessionCreate(0, int32(cfg.Width), int32(cfg.Height), codecH264, spec, 0, 0, encodedCallback(), e.id, &e.session); st != 0 || e.session == 0 {
		sessions.Delete(e.id)
		return nil, fmt.Errorf("videotoolbox: %w: no encoder of H.264 for %dx%d: status %d", ggvd.ErrUnavailable, cfg.Width, cfg.Height, st)
	}
	fail := func(what string, st int32) (*Encoder, error) {
		e.Close()
		return nil, fmt.Errorf("videotoolbox: %w: the encoder does not take %s: status %d", ggvd.ErrUnavailable, what, st)
	}
	// A frame out for each frame in, at once.
	if st := vtSessionSetProperty(e.session, keyRealTime, cfTrue); st != 0 {
		return fail("real time", st)
	}
	if st := vtSessionSetProperty(e.session, keyAllowReordering, cfFalse); st != 0 {
		return fail("frames in their order", st)
	}
	profile := profileHigh
	switch o.Profile {
	case Main:
		profile = profileMain
	case ConstrainedBaseline:
		if profile = profileConstrained; profile == 0 {
			profile = profileBaseline
		}
	}
	if st := vtSessionSetProperty(e.session, keyProfileLevel, profile); st != 0 {
		return fail("the profile", st)
	}
	if st := setNumber(e.session, keyAverageBitRate, int32(cfg.Bitrate)); st != 0 {
		return fail("a bitrate", st)
	}
	e.limit = o.Limit
	if e.limit {
		if st := setLimit(e.session, limitOf(int64(cfg.Bitrate))); st != 0 {
			return fail("a limit of the bitrate", st)
		}
	}
	e.applied = int64(cfg.Bitrate)
	e.bitrate.Store(int64(cfg.Bitrate))
	setNumber(e.session, keyExpectedFrameRate, int32(cfg.FrameRate))
	// Without an interval there is a key frame when one is asked for,
	// and no other.
	interval := int32(cfg.KeyInterval)
	if interval <= 0 {
		interval = 1 << 30
	}
	if st := setNumber(e.session, keyMaxKeyFrameInterval, interval); st != 0 {
		return fail("an interval of key frames", st)
	}
	// The colors of high definition video, which Convert makes too.
	if keyYCbCrMatrix != 0 && valueBT709Matrix != 0 {
		vtSessionSetProperty(e.session, keyColorPrimaries, valueBT709Primaries)
		vtSessionSetProperty(e.session, keyTransferFunction, valueBT709Transfer)
		vtSessionSetProperty(e.session, keyYCbCrMatrix, valueBT709Matrix)
	}
	if st := vtCompressionSessionPrepareToEncodeFrames(e.session); st != 0 {
		return fail("frames", st)
	}
	e.hardware = propertyBool(e.session, keyUsingHardwareEncoder)
	e.name = propertyString(e.session, keyEncoderID)
	e.keyProperties = dictionary(frameForceKey, cfTrue)
	return e, nil
}

// Hardware reports whether the GPU or the media engine of the Mac
// encodes, as VideoToolbox says. It says nothing of the encoder that
// LowLatency chooses, for which this is false.
func (e *Encoder) Hardware() bool { return e.hardware }

// Name is the name VideoToolbox has for the encoder it chose.
func (e *Encoder) Name() string { return e.name }

// SetBitrate changes the bitrate aimed at, from the next frame on.
func (e *Encoder) SetBitrate(bitsPerSecond int) error {
	if bitsPerSecond <= 0 {
		return fmt.Errorf("videotoolbox: a bitrate of %d", bitsPerSecond)
	}
	e.bitrate.Store(int64(bitsPerSecond))
	return nil
}

// ForceKeyFrame makes the next frame a key frame.
func (e *Encoder) ForceKeyFrame() { e.forceKey.Store(true) }

// input is the buffer of the system for a frame: the frame's own, or
// one that the frame is converted into.
func (e *Encoder) input(f *ggvd.Frame) (uintptr, error) {
	if f.CVPixelBuffer != 0 {
		if w, h := apple.CVPixelBufferGetWidth(f.CVPixelBuffer), apple.CVPixelBufferGetHeight(f.CVPixelBuffer); w != e.cfg.Width || h != e.cfg.Height {
			return 0, fmt.Errorf("videotoolbox: a buffer of %dx%d for an encoder of %dx%d", w, h, e.cfg.Width, e.cfg.Height)
		}
		return f.CVPixelBuffer, nil
	}
	if !f.InMemory() {
		return 0, errors.New("videotoolbox: a frame that is neither in CPU memory nor a buffer of macOS")
	}
	if e.buffer == 0 {
		surface := dictionary()
		format := number(apple.PixelFormatNV12)
		attrs := dictionary(bufferIOSurface, surface, bufferPixelFormat, format)
		st := apple.CVPixelBufferCreate(0, e.cfg.Width, e.cfg.Height, apple.PixelFormatNV12, attrs, &e.buffer)
		apple.CFRelease(attrs)
		apple.CFRelease(format)
		apple.CFRelease(surface)
		if st != 0 || e.buffer == 0 {
			e.buffer = 0
			return 0, fmt.Errorf("videotoolbox: no buffer for the frames: status %d", st)
		}
	}
	if st := apple.CVPixelBufferLockBaseAddress(e.buffer, 0); st != 0 {
		return 0, fmt.Errorf("videotoolbox: the buffer for the frames: status %d", st)
	}
	defer apple.CVPixelBufferUnlockBaseAddress(e.buffer, 0)
	into := &ggvd.Frame{Format: ggvd.FormatNV12, Width: e.cfg.Width, Height: e.cfg.Height}
	for i := range 2 {
		base := apple.CVPixelBufferGetBaseAddressOfPlane(e.buffer, i)
		stride := apple.CVPixelBufferGetBytesPerRowOfPlane(e.buffer, i)
		rows := apple.CVPixelBufferGetHeightOfPlane(e.buffer, i)
		if base == nil || stride < e.cfg.Width || rows <= 0 {
			return 0, errors.New("videotoolbox: the buffer for the frames has no planes")
		}
		into.Planes[i] = ggvd.Plane{Data: unsafe.Slice((*byte)(base), stride*rows), Stride: stride}
	}
	if err := ggvd.Convert(into, f); err != nil {
		return 0, err
	}
	return e.buffer, nil
}

// Encode codes the frame. A frame of package sckit, or another with
// its CVPixelBuffer, is coded from that buffer as it is; others are
// converted on the processor.
func (e *Encoder) Encode(f *ggvd.Frame) (ggvd.Packet, error) {
	if err := f.Check(); err != nil {
		return ggvd.Packet{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ggvd.Packet{}, ggvd.ErrClosed
	}
	if f.Width != e.cfg.Width || f.Height != e.cfg.Height {
		return ggvd.Packet{}, fmt.Errorf("videotoolbox: a frame of %dx%d for an encoder of %dx%d", f.Width, f.Height, e.cfg.Width, e.cfg.Height)
	}
	image, err := e.input(f)
	if err != nil {
		return ggvd.Packet{}, err
	}
	if want := e.bitrate.Load(); want != e.applied {
		if st := setNumber(e.session, keyAverageBitRate, int32(min(want, 1<<30))); st != 0 {
			return ggvd.Packet{}, fmt.Errorf("videotoolbox: the bitrate: status %d", st)
		}
		if e.limit {
			if st := setLimit(e.session, limitOf(want)); st != 0 {
				return ggvd.Packet{}, fmt.Errorf("videotoolbox: the limit of the bitrate: status %d", st)
			}
		}
		e.applied = want
	}
	var properties uintptr
	if e.forceKey.Swap(false) {
		properties = e.keyProperties
	}
	// The times of the frames go forward for the encoder, whatever
	// the frames say.
	pts := int64(f.PTS / time.Microsecond)
	if e.frames > 0 && pts <= e.lastPTS {
		pts = e.lastPTS + 1
	}
	e.lastPTS = pts
	e.frames++

	e.cb.Lock()
	e.got, e.dropped, e.status, e.key = false, false, 0, false
	e.out = e.out[:0]
	e.cb.Unlock()
	if st := vtCompressionSessionEncodeFrame(e.session, image, apple.MakeTime(pts, 1_000_000), apple.Time{}, properties, 0, nil); st != 0 {
		return ggvd.Packet{}, fmt.Errorf("videotoolbox: encoding a frame: status %d", st)
	}
	// The frame is waited for: the callback has run when this returns.
	if st := vtCompressionSessionCompleteFrames(e.session, apple.Time{}); st != 0 {
		return ggvd.Packet{}, fmt.Errorf("videotoolbox: finishing a frame: status %d", st)
	}
	e.cb.Lock()
	defer e.cb.Unlock()
	if e.status != 0 {
		return ggvd.Packet{}, fmt.Errorf("videotoolbox: the encoder failed: status %d", e.status)
	}
	if !e.got && !e.dropped {
		return ggvd.Packet{}, errors.New("videotoolbox: the encoder gave no packet for the frame")
	}
	if e.dropped || len(e.out) == 0 {
		return ggvd.Packet{PTS: f.PTS}, nil
	}
	return ggvd.Packet{Data: e.out, PTS: f.PTS, Key: e.key}, nil
}

// limitOf is the bytes in a second that Options.Limit allows for a
// bitrate: one and a half times it.
func limitOf(bitrate int64) int32 { return int32(min(bitrate*3/16, 1<<30)) }

// frameDropped is kVTEncodeInfo_FrameDropped.
const frameDropped = 2

// encoded takes the packet of a frame from VideoToolbox, which has the
// units of the stream after their lengths, and writes it as a byte
// stream: a start code before each unit, and the parameter sets before
// a key frame.
func (e *Encoder) encoded(status int32, flags uint32, sample uintptr) {
	e.cb.Lock()
	defer e.cb.Unlock()
	e.status = status
	if status != 0 {
		return
	}
	if flags&frameDropped != 0 || sample == 0 {
		e.dropped = true
		return
	}
	data := apple.CMSampleBufferGetDataBuffer(sample)
	if data == 0 {
		e.dropped = true
		return
	}
	n := cmBlockBufferGetDataLength(data)
	if n <= 0 {
		e.dropped = true
		return
	}
	if cap(e.raw) < n {
		e.raw = make([]byte, n+n/2)
	}
	e.raw = e.raw[:n]
	if st := cmBlockBufferCopyDataBytes(data, 0, n, unsafe.Pointer(&e.raw[0])); st != 0 {
		e.status = st
		return
	}
	format := apple.CMSampleBufferGetFormatDescription(sample)
	lengthSize := int32(4)
	var sets int
	if format != 0 {
		if st := cmVideoFormatDescriptionGetH264ParameterSetAtIndex(format, 0, nil, nil, &sets, &lengthSize); st != 0 {
			sets = 0
			lengthSize = 4
		}
	}
	if lengthSize < 1 || lengthSize > 4 {
		e.status = -1
		return
	}
	// The units, to know whether the frame is a key frame.
	key := false
	for at := 0; at+int(lengthSize) <= n; {
		size := 0
		for i := range int(lengthSize) {
			size = size<<8 | int(e.raw[at+i])
		}
		at += int(lengthSize)
		if size <= 0 || at+size > n {
			break
		}
		if e.raw[at]&0x1f == 5 {
			key = true
		}
		at += size
	}
	if key {
		for i := range sets {
			var set unsafe.Pointer
			var size int
			if st := cmVideoFormatDescriptionGetH264ParameterSetAtIndex(format, i, &set, &size, nil, nil); st != 0 || set == nil || size <= 0 {
				continue
			}
			e.out = append(e.out, startCode...)
			e.out = append(e.out, unsafe.Slice((*byte)(set), size)...)
		}
	}
	for at := 0; at+int(lengthSize) <= n; {
		size := 0
		for i := range int(lengthSize) {
			size = size<<8 | int(e.raw[at+i])
		}
		at += int(lengthSize)
		if size <= 0 || at+size > n {
			break
		}
		e.out = append(e.out, startCode...)
		e.out = append(e.out, e.raw[at:at+size]...)
		at += size
	}
	e.key = key
	e.got = true
}

// Close frees the encoder.
func (e *Encoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	if e.session != 0 {
		vtCompressionSessionInvalidate(e.session)
		apple.CFRelease(e.session)
		e.session = 0
	}
	sessions.Delete(e.id)
	if e.buffer != 0 {
		apple.CFRelease(e.buffer)
		e.buffer = 0
	}
	if e.keyProperties != 0 {
		apple.CFRelease(e.keyProperties)
		e.keyProperties = 0
	}
	return nil
}
