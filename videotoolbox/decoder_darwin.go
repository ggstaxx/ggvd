//go:build darwin && !ios && (amd64 || arm64)

package videotoolbox

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/internal/apple"
	"github.com/ggstaxx/ggvd/internal/avc"
)

// Decoder is a decoder of VideoToolbox.
//
// The stream comes from other people. Its parameter sets and the
// headers of its slices are read here first, by the parser that the
// rest of ggvd uses: a stream that is too large, or that lacks a
// picture it refers to, does not reach VideoToolbox. What does is
// decoded by the system, which answers a damaged picture with an error.
type Decoder struct {
	o DecoderOptions

	mu      sync.Mutex
	closed  bool
	id      uintptr
	session uintptr
	format  uintptr
	// sps and pps are the sets the session was made for, and newSPS
	// and newPPS the last that came.
	sps, pps       []byte
	newSPS, newPPS []byte
	sets           avc.Sets
	parsed         *avc.SPS
	hardware       bool

	// needKey says that nothing is decoded before the next key frame,
	// and prevRef is the number of the last picture that others refer
	// to.
	needKey bool
	prevRef uint32

	// units is the packet as VideoToolbox takes it: each unit after
	// its length.
	units []byte

	// What the callback leaves, under cb.
	cb     sync.Mutex
	status int32
	image  uintptr
}

var _ ggvd.Decoder = (*Decoder)(nil)

var (
	decodedOnce sync.Once
	decodedFn   uintptr
)

// decodedCallback is the function that VideoToolbox calls with a
// decoded picture. It has two times after these arguments, which are
// not read: the function takes what comes before them.
func decodedCallback() uintptr {
	decodedOnce.Do(func() {
		decodedFn = purego.NewCallback(func(refcon, source, status, flags, image uintptr) uintptr {
			if d, ok := sessions.Load(refcon); ok {
				d := d.(*Decoder)
				d.cb.Lock()
				d.status = int32(status)
				if int32(status) == 0 && image != 0 {
					if d.image != 0 {
						apple.CFRelease(d.image)
					}
					d.image = apple.CFRetain(image)
				}
				d.cb.Unlock()
			}
			return 0
		})
	})
	return decodedFn
}

// NewDecoder makes a decoder. The error wraps ggvd.ErrUnavailable where
// there is no VideoToolbox. Whether this Mac decodes a stream shows
// with its first key frame.
func NewDecoder(o DecoderOptions) (*Decoder, error) {
	if err := load(); err != nil {
		return nil, fmt.Errorf("videotoolbox: %w", err)
	}
	if o.Software && o.RequireHardware {
		return nil, errors.New("videotoolbox: a decoder both on the processor and not on it")
	}
	if o.MaxWidth <= 0 {
		o.MaxWidth = 3840
	}
	if o.MaxHeight <= 0 {
		o.MaxHeight = 2160
	}
	d := &Decoder{o: o, needKey: true}
	d.id = register(d)
	return d, nil
}

// Hardware reports whether the GPU or the media engine of the Mac
// decodes the stream, as VideoToolbox says, once a key frame came.
func (d *Decoder) Hardware() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hardware
}

func keyNeeded(why string) error {
	return fmt.Errorf("videotoolbox: %s: %w", why, ggvd.ErrKeyFrameNeeded)
}

// configure makes the session for the parameter sets that came, when
// they are not those it has.
func (d *Decoder) configure() error {
	if d.session != 0 && bytes.Equal(d.sps, d.newSPS) && bytes.Equal(d.pps, d.newPPS) {
		return nil
	}
	s := d.parsed
	if s.Width() <= 0 || s.Height() <= 0 || !s.Fits(d.o.MaxWidth, d.o.MaxHeight) {
		return fmt.Errorf("videotoolbox: %w: pictures of %dx%d in %dx%d", ggvd.ErrUnsupported, s.Width(), s.Height(), 16*s.WidthMbs, 16*s.HeightMbs)
	}
	sets := [2]unsafe.Pointer{unsafe.Pointer(&d.newSPS[0]), unsafe.Pointer(&d.newPPS[0])}
	sizes := [2]int{len(d.newSPS), len(d.newPPS)}
	var format uintptr
	if st := cmVideoFormatDescriptionCreateFromH264ParameterSets(0, 2, &sets[0], &sizes[0], 4, &format); st != 0 || format == 0 {
		return keyNeeded(fmt.Sprintf("the parameter sets are not taken, status %d", st))
	}
	if d.session != 0 && vtDecompressionSessionCanAcceptFormatDescription(d.session, format) {
		apple.CFRelease(d.format)
		d.format = format
		d.sps, d.pps = append(d.sps[:0], d.newSPS...), append(d.pps[:0], d.newPPS...)
		return nil
	}
	d.unconfigure()

	spec := dictionary(specEnableHardwareDecoder, boolean(!d.o.Software))
	defer apple.CFRelease(spec)
	if d.o.RequireHardware {
		cfDictionarySetValue(spec, specRequireHardwareDecoder, cfTrue)
	}
	// Pictures of luma and chroma, in memory that the GPU shares.
	surface := dictionary()
	defer apple.CFRelease(surface)
	pixels := number(apple.PixelFormatNV12)
	defer apple.CFRelease(pixels)
	attrs := dictionary(bufferPixelFormat, pixels, bufferIOSurface, surface)
	defer apple.CFRelease(attrs)
	record := callbackRecord{fn: decodedCallback(), refcon: d.id}
	var session uintptr
	if st := vtDecompressionSessionCreate(0, format, spec, attrs, &record, &session); st != 0 || session == 0 {
		apple.CFRelease(format)
		return fmt.Errorf("videotoolbox: %w: no decoder for H.264 profile %d of %dx%d: status %d", ggvd.ErrUnsupported, s.ProfileIDC, s.Width(), s.Height(), st)
	}
	d.session, d.format = session, format
	d.sps, d.pps = append(d.sps[:0], d.newSPS...), append(d.pps[:0], d.newPPS...)
	d.hardware = propertyBool(session, keyUsingHardwareDecoder)
	return nil
}

func (d *Decoder) unconfigure() {
	if d.session != 0 {
		vtDecompressionSessionWaitForAsynchronousFrames(d.session)
		vtDecompressionSessionInvalidate(d.session)
		apple.CFRelease(d.session)
		d.session = 0
	}
	if d.format != 0 {
		apple.CFRelease(d.format)
		d.format = 0
	}
}

// Decode decodes a packet. The frame is a buffer of the system, in
// memory that the GPU shares: its planes can be read, and its
// CVPixelBuffer is the buffer itself.
func (d *Decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, ggvd.ErrClosed
	}
	// The units of the packet: parameter sets are kept, and slices go
	// to the decoder after their lengths.
	d.units = d.units[:0]
	var first *avc.SliceHeader
	key, slices := false, 0
	for unit := range h264.Units(packet.Data) {
		switch h264.Type(unit) {
		case h264.SPS:
			s, err := avc.ParseSPS(unit)
			if err != nil {
				d.needKey = true
				return nil, keyNeeded("a sequence parameter set that cannot be read")
			}
			d.sets.PutSPS(s)
			d.parsed = s
			d.newSPS = append(d.newSPS[:0], unit...)
		case h264.PPS:
			p, err := avc.ParsePPS(unit)
			if err != nil {
				d.needKey = true
				return nil, keyNeeded("a picture parameter set that cannot be read")
			}
			d.sets.PutPPS(p)
			d.newPPS = append(d.newPPS[:0], unit...)
		case 1, h264.IDR:
			h, _, _, err := avc.ParseSliceHeader(unit, &d.sets)
			if err != nil {
				d.needKey = true
				return nil, keyNeeded("a slice that cannot be read")
			}
			if h.Type == avc.SliceB {
				d.needKey = true
				return nil, fmt.Errorf("videotoolbox: %w: pictures out of order", ggvd.ErrUnsupported)
			}
			if first == nil {
				first = h
			}
			key = key || h.IDR()
			slices++
			n := len(unit)
			d.units = append(d.units, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
			d.units = append(d.units, unit...)
		}
	}
	if slices == 0 {
		return nil, nil
	}
	if d.needKey && !key {
		return nil, keyNeeded("no key frame yet")
	}
	if d.parsed == nil || len(d.newSPS) == 0 || len(d.newPPS) == 0 {
		d.needKey = true
		return nil, keyNeeded("a picture without its parameter sets")
	}
	// A picture whose number does not follow that of the last one
	// refers to pictures that did not come.
	if !key {
		max := uint32(1) << d.parsed.Log2MaxFrameNum
		if first.FrameNum != d.prevRef && first.FrameNum != (d.prevRef+1)%max {
			d.needKey = true
			return nil, keyNeeded("pictures were lost")
		}
	}
	if key {
		if err := d.configure(); err != nil {
			d.needKey = true
			return nil, err
		}
	}
	if d.session == 0 {
		d.needKey = true
		return nil, keyNeeded("no key frame yet")
	}

	// The packet in memory of the system, which the decoder may keep.
	var block, sample uintptr
	n := len(d.units)
	// kCMBlockBufferAssureMemoryNowFlag is 1.
	if st := cmBlockBufferCreateWithMemoryBlock(0, nil, n, 0, 0, 0, n, 1, &block); st != 0 || block == 0 {
		return nil, fmt.Errorf("videotoolbox: memory for a packet: status %d", st)
	}
	defer apple.CFRelease(block)
	if st := cmBlockBufferReplaceDataBytes(unsafe.Pointer(&d.units[0]), block, 0, n); st != 0 {
		return nil, fmt.Errorf("videotoolbox: memory for a packet: status %d", st)
	}
	if st := cmSampleBufferCreateReady(0, block, d.format, 1, 0, 0, 1, &n, &sample); st != 0 || sample == 0 {
		return nil, fmt.Errorf("videotoolbox: a packet for the decoder: status %d", st)
	}
	defer apple.CFRelease(sample)

	d.cb.Lock()
	if d.image != 0 {
		apple.CFRelease(d.image)
	}
	d.image, d.status = 0, 0
	d.cb.Unlock()
	// Without flags the picture is decoded before this returns, and
	// the callback has run.
	st := vtDecompressionSessionDecodeFrame(d.session, sample, 0, 0, nil)
	d.cb.Lock()
	image, status := d.image, d.status
	d.image = 0
	d.cb.Unlock()
	if st != 0 || status != 0 || image == 0 {
		if image != 0 {
			apple.CFRelease(image)
		}
		d.needKey = true
		return nil, keyNeeded(fmt.Sprintf("a picture that is not decoded, status %d and %d", st, status))
	}
	d.needKey = false
	if key {
		d.prevRef = 0
	} else if first.RefIDC != 0 {
		d.prevRef = first.FrameNum
	}
	f, err := d.frame(image)
	if err != nil {
		apple.CFRelease(image)
		d.needKey = true
		return nil, err
	}
	f.PTS = packet.PTS
	return f, nil
}

// frame lends the picture in a buffer of the system, which the frame
// keeps until it is released.
func (d *Decoder) frame(image uintptr) (*ggvd.Frame, error) {
	format := apple.CVPixelBufferGetPixelFormatType(image)
	if format != apple.PixelFormatNV12 && format != apple.PixelFormatNV12Full {
		return nil, fmt.Errorf("videotoolbox: %w: pictures in the format %#x", ggvd.ErrUnsupported, format)
	}
	if st := apple.CVPixelBufferLockBaseAddress(image, apple.LockReadOnly); st != 0 {
		return nil, fmt.Errorf("videotoolbox: the memory of a picture: status %d", st)
	}
	f := &ggvd.Frame{
		Format:        ggvd.FormatNV12,
		Width:         apple.CVPixelBufferGetWidth(image),
		Height:        apple.CVPixelBufferGetHeight(image),
		CVPixelBuffer: image,
		Color:         ggvd.Color{Matrix: ggvd.MatrixBT709, FullRange: format == apple.PixelFormatNV12Full},
	}
	if s := d.parsed; s != nil && s.HasColor && (s.Matrix == 5 || s.Matrix == 6) {
		f.Color.Matrix = ggvd.MatrixBT601
	}
	for i := range 2 {
		base := apple.CVPixelBufferGetBaseAddressOfPlane(image, i)
		stride := apple.CVPixelBufferGetBytesPerRowOfPlane(image, i)
		rows := apple.CVPixelBufferGetHeightOfPlane(image, i)
		if base == nil || stride < f.Width || rows < (f.Height+i)/(1+i) {
			apple.CVPixelBufferUnlockBaseAddress(image, apple.LockReadOnly)
			return nil, errors.New("videotoolbox: a picture without its planes")
		}
		f.Planes[i] = ggvd.Plane{Data: unsafe.Slice((*byte)(base), stride*rows), Stride: stride}
	}
	f.OnRelease(func(*ggvd.Frame) {
		apple.CVPixelBufferUnlockBaseAddress(image, apple.LockReadOnly)
		apple.CFRelease(image)
	})
	return f, nil
}

// Close frees the decoder. A frame that is still lent stays as it is
// until it is released.
func (d *Decoder) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	d.unconfigure()
	sessions.Delete(d.id)
	d.cb.Lock()
	if d.image != 0 {
		apple.CFRelease(d.image)
		d.image = 0
	}
	d.cb.Unlock()
	return nil
}
