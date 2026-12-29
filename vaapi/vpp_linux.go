//go:build linux

package vaapi

import (
	"fmt"
	"unsafe"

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

// process copies a frame of red, green and blue to a surface as it is,
// and has the GPU convert that into the input surface.
func (e *Encoder) process(frame *ggvd.Frame) error {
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
	if err != nil {
		return err
	}

	// Red, green and blue in the full range go in, and BT.709 in the
	// range of video comes out: what Convert makes, and what the stream
	// says it holds.
	param := pipelineParam{
		surface: p.rgb, surfaceRegion: &p.region, outputRegion: &p.region,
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
