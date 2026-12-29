//go:build linux

package vaapi

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// The video processor of va_vpp.h, which here turns a picture of red,
// green and blue into the NV12 that the encoder takes, on the GPU.

const (
	profileNone         = 0xffffffff
	entrypointVideoProc = 10
	bufProcPipeline     = 41
	rtFormatRGB32       = 0x20000
	colorStandardBT709  = 2
	rangeReduced        = 1
	rangeFull           = 2
)

type rectangle struct {
	// Its left and top, which are zero here.
	_, _          int16
	width, height uint16
}

type colorProperties struct {
	chromaSampleLocation    uint8
	colorRange              uint8
	colourPrimaries         uint8
	transferCharacteristics uint8
	matrixCoefficients      uint8
	_                       [3]uint8
}

type pipelineParam struct {
	surface               uint32
	surfaceRegion         *rectangle
	surfaceColorStandard  uint32
	outputRegion          *rectangle
	outputBackgroundColor uint32
	outputColorStandard   uint32
	pipelineFlags         uint32
	filterFlags           uint32
	filters               unsafe.Pointer
	numFilters            uint32
	// References, blending, mirroring and rotation, which are not
	// used.
	_           [72]byte
	inputColor  colorProperties
	outputColor colorProperties
	_           [76]byte
}

// processor is the video processor of an encoder.
type processor struct {
	config, context uint32
	// rgb is the surface that frames of format are copied to.
	rgb    uint32
	format ggvd.PixelFormat
	// region is the picture in both surfaces. The driver reads it when
	// the picture ends, so it stays where it is.
	region rectangle
	// surfaces are the DMA-BUFs that frames came in, as surfaces of
	// their own, and noImport says that the device takes none.
	surfaces map[bufferKey]uint32
	noImport bool
}

const (
	surfaceMemoryType     = 6
	surfaceExternalBuffer = 7
	memTypeDRMPrime2      = 0x40000000
	genericTypePointer    = 3
	// maxImported is how many surfaces of DMA-BUFs are kept: more than
	// a capture has buffers.
	maxImported = 8
)

// primeDescriptor is VADRMPRIMESurfaceDescriptor.
type primeDescriptor struct {
	fourcc        uint32
	width, height uint32
	numObjects    uint32
	objects       [4]struct {
		fd       int32
		size     uint32
		modifier uint64
	}
	numLayers uint32
	layers    [4]struct {
		drmFormat   uint32
		numPlanes   uint32
		objectIndex [4]uint32
		offset      [4]uint32
		pitch       [4]uint32
	}
}

// bufferKey names a DMA-BUF for as long as it lives: the number of a
// file descriptor comes again for another.
type bufferKey struct{ dev, ino uint64 }

// imported is the surface that is the DMA-BUF of a frame, made when the
// buffer is first seen. ok is false for a frame that has none, or one
// that the device does not take: such a frame is copied.
func (e *Encoder) imported(frame *ggvd.Frame) (surface uint32, ok bool) {
	p, v, d := e.proc, e.d.va, frame.DMABuf
	if d == nil || len(d.Planes) != 1 || p.noImport {
		return 0, false
	}
	// The DRM formats of red, green and blue in 32 bits, which name
	// their bytes from the last to the first. Alpha is not looked at.
	var format ggvd.PixelFormat
	switch d.FourCC {
	case 'X' | 'R'<<8 | '2'<<16 | '4'<<24, 'A' | 'R'<<8 | '2'<<16 | '4'<<24:
		format = ggvd.FormatBGRX
	case 'X' | 'B'<<8 | '2'<<16 | '4'<<24, 'A' | 'B'<<8 | '2'<<16 | '4'<<24:
		format = ggvd.FormatRGBX
	default:
		return 0, false
	}
	plane := d.Planes[0]
	var st unix.Stat_t
	if unix.Fstat(plane.FD, &st) != nil {
		return 0, false
	}
	key := bufferKey{uint64(st.Dev), st.Ino}
	if s, ok := p.surfaces[key]; ok {
		return s, true
	}
	if len(p.surfaces) >= maxImported {
		e.dropImported()
	}
	desc := &primeDescriptor{fourcc: fourccRGB(format), width: uint32(frame.Width), height: uint32(frame.Height), numObjects: 1, numLayers: 1}
	desc.objects[0].fd = int32(plane.FD)
	desc.objects[0].size = plane.Offset + plane.Stride*uint32(frame.Height)
	desc.objects[0].modifier = d.Modifier
	desc.layers[0].drmFormat, desc.layers[0].numPlanes = d.FourCC, 1
	desc.layers[0].offset[0], desc.layers[0].pitch[0] = plane.Offset, plane.Stride
	// The descriptor is on the heap and pinned: the driver is given its
	// address as a number.
	var pin runtime.Pinner
	pin.Pin(desc)
	defer pin.Unpin()
	attribs := [2]surfaceAttrib{
		{typ: surfaceMemoryType, flags: surfaceSettable, valueType: genericTypeInt, value: memTypeDRMPrime2},
		{typ: surfaceExternalBuffer, flags: surfaceSettable, valueType: genericTypePointer, value: uint64(uintptr(unsafe.Pointer(desc)))},
	}
	if e.d.check("vaCreateSurfaces", dl.Call(v.createSurfaces, e.dpy(), rtFormatRGB32, uintptr(frame.Width), uintptr(frame.Height), uintptr(unsafe.Pointer(&surface)), 1, uintptr(unsafe.Pointer(&attribs[0])), 2)) != nil {
		// A device that takes no buffer of another is not asked again.
		p.noImport = true
		return 0, false
	}
	if p.surfaces == nil {
		p.surfaces = map[bufferKey]uint32{}
	}
	p.surfaces[key] = surface
	return surface, true
}

// dropImported lets go of the surfaces of DMA-BUFs.
func (e *Encoder) dropImported() {
	for key, s := range e.proc.surfaces {
		dl.Call(e.d.va.destroySurfaces, e.dpy(), uintptr(unsafe.Pointer(&s)), 1)
		delete(e.proc.surfaces, key)
	}
}

// fourccRGB is the VA format of a pixel format of red, green and blue,
// without its alpha: the processor would blend with it.
func fourccRGB(f ggvd.PixelFormat) uint32 {
	switch f {
	case ggvd.FormatBGRX, ggvd.FormatBGRA:
		return 'B' | 'G'<<8 | 'R'<<16 | 'X'<<24
	case ggvd.FormatRGBX, ggvd.FormatRGBA:
		return 'R' | 'G'<<8 | 'B'<<16 | 'X'<<24
	}
	return 0
}

// openProcessor makes the video processor, if the device has one.
func (e *Encoder) openProcessor() error {
	v := e.d.va
	p := &processor{config: invalidID, context: invalidID, rgb: invalidID}
	p.region = rectangle{width: uint16(e.cfg.Width), height: uint16(e.cfg.Height)}
	if err := e.d.check("vaCreateConfig", dl.Call(v.createConfig, e.dpy(), profileNone, entrypointVideoProc, 0, 0, uintptr(unsafe.Pointer(&p.config)))); err != nil {
		return err
	}
	e.proc = p
	w, h := uintptr(16*e.stream.mbWidth()), uintptr(16*e.stream.mbHeight())
	if err := e.d.check("vaCreateContext", dl.Call(v.createContext, e.dpy(), uintptr(p.config), w, h, 0, 0, 0, uintptr(unsafe.Pointer(&p.context)))); err != nil {
		e.closeProcessor()
		return err
	}
	return nil
}

func (e *Encoder) closeProcessor() {
	p, v := e.proc, e.d.va
	if p == nil {
		return
	}
	e.dropImported()
	e.proc = nil
	if p.rgb != invalidID {
		dl.Call(v.destroySurfaces, e.dpy(), uintptr(unsafe.Pointer(&p.rgb)), 1)
	}
	if p.context != invalidID {
		dl.Call(v.destroyContext, e.dpy(), uintptr(p.context))
	}
	if p.config != invalidID {
		dl.Call(v.destroyConfig, e.dpy(), uintptr(p.config))
	}
}

// process has the GPU convert a frame of red, green and blue into the
// input surface: from the memory of the frame itself when that is the
// GPU's, and from a surface the frame is copied to when it is not.
func (e *Encoder) process(frame *ggvd.Frame) error {
	if surface, ok := e.imported(frame); ok {
		if e.convert(surface) == nil {
			return nil
		}
		// Frames are copied from now on, if they can be.
		e.dropImported()
		e.proc.noImport = true
	}
	if !frame.InMemory() {
		return errors.New("vaapi: the device does not take the DMA-BUF of the frame, which is not in CPU memory")
	}
	if err := e.copyIn(frame); err != nil {
		return err
	}
	return e.convert(e.proc.rgb)
}

// copyIn copies a frame of red, green and blue to the surface for them.
func (e *Encoder) copyIn(frame *ggvd.Frame) error {
	p, v := e.proc, e.d.va
	if p.rgb == invalidID || p.format != frame.Format {
		if p.rgb != invalidID {
			dl.Call(v.destroySurfaces, e.dpy(), uintptr(unsafe.Pointer(&p.rgb)), 1)
			p.rgb = invalidID
		}
		format := surfaceAttrib{typ: surfacePixelFmt, flags: surfaceSettable, valueType: genericTypeInt, value: uint64(fourccRGB(frame.Format))}
		if err := e.d.check("vaCreateSurfaces", dl.Call(v.createSurfaces, e.dpy(), rtFormatRGB32, uintptr(e.cfg.Width), uintptr(e.cfg.Height), uintptr(unsafe.Pointer(&p.rgb)), 1, uintptr(unsafe.Pointer(&format)), 1)); err != nil {
			p.rgb = invalidID
			return err
		}
		p.format = frame.Format
	}

	var img image
	if err := e.d.check("vaDeriveImage", dl.Call(v.deriveImage, e.dpy(), uintptr(p.rgb), uintptr(unsafe.Pointer(&img)))); err != nil {
		return err
	}
	var mem unsafe.Pointer
	err := e.d.check("vaMapBuffer", dl.Call(v.mapBuffer, e.dpy(), uintptr(img.buf), uintptr(unsafe.Pointer(&mem))))
	if err == nil {
		row, pitch := 4*e.cfg.Width, int(img.pitches[0])
		if img.numPlanes != 1 || pitch < row || int(img.offsets[0])+pitch*(e.cfg.Height-1)+row > int(img.dataSize) {
			err = fmt.Errorf("vaapi: a surface of red, green and blue with %d planes and rows of %d bytes", img.numPlanes, pitch)
		} else {
			dst := unsafe.Slice((*byte)(mem), img.dataSize)[img.offsets[0]:]
			src := frame.Planes[0]
			for y := range e.cfg.Height {
				copy(dst[y*pitch:][:row], src.Data[y*src.Stride:])
			}
		}
		dl.Call(v.unmapBuffer, e.dpy(), uintptr(img.buf))
	}
	dl.Call(v.destroyImage, e.dpy(), uintptr(img.id))
	return err
}

// convert has the GPU turn a surface of red, green and blue into the
// input surface.
func (e *Encoder) convert(surface uint32) error {
	p, v := e.proc, e.d.va
	// Red, green and blue in the full range go in, and BT.709 in the
	// range of video comes out: what Convert makes, and what the stream
	// says it holds.
	param := pipelineParam{
		surface: surface, surfaceRegion: &p.region, outputRegion: &p.region,
		outputBackgroundColor: 0xff000000, outputColorStandard: colorStandardBT709,
	}
	param.inputColor.colorRange = rangeFull
	param.outputColor.colorRange = rangeReduced
	buffer, err := e.bufferIn(p.context, bufProcPipeline, unsafe.Sizeof(param), unsafe.Pointer(&param))
	if err != nil {
		return err
	}
	defer dl.Call(v.destroyBuffer, e.dpy(), uintptr(buffer))
	if err := e.d.check("vaBeginPicture", dl.Call(v.beginPicture, e.dpy(), uintptr(p.context), uintptr(e.input))); err != nil {
		return err
	}
	err = e.d.check("vaRenderPicture", dl.Call(v.renderPicture, e.dpy(), uintptr(p.context), uintptr(unsafe.Pointer(&buffer)), 1))
	if endErr := e.d.check("vaEndPicture", dl.Call(v.endPicture, e.dpy(), uintptr(p.context))); err == nil {
		err = endErr
	}
	return err
}
