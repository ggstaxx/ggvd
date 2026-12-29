//go:build linux

package vaapi

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/avc"
	"github.com/ggstaxx/ggvd/internal/dl"
)

const (
	exportReadOnly = 1
	exportComposed = 8

	colorStandardBT601 = 1

	// maxExported is how many frames in GPU memory a decoder lends at
	// a time: what a window holds while it draws, and some more.
	maxExported = 12
)

// exported is a surface of red, green and blue that decoded pictures are
// converted to, and the DMA-BUF it is.
type exported struct {
	surface uint32
	fd      int
	dma     ggvd.DMABuf
	lent    bool
}

// exporter gives the decoded pictures of one size as frames in GPU
// memory. A frame may be released from any goroutine, and after the
// decoder is closed: the mutex guards what that touches.
type exporter struct {
	config, context uint32
	width, height   int
	// Where the picture is in the decoded surface, and in the one it
	// is converted to. The driver reads them when the conversion ends.
	from, to rectangle

	mu     sync.Mutex
	closed bool
	outs   []*exported
}

// release takes a frame back.
func (x *exporter) release(out *exported) {
	x.mu.Lock()
	defer x.mu.Unlock()
	out.lent = false
	if x.closed {
		// The surface is gone, and the descriptor kept its memory.
		unix.Close(out.fd)
	}
}

// openExporter makes the video processor for pictures of a sequence.
func (d *Decoder) openExporter(sps *avc.SPS) (*exporter, error) {
	v := d.d.va
	x := &exporter{config: invalidID, context: invalidID, width: sps.Width(), height: sps.Height()}
	x.from = rectangle{x: int16(sps.CropLeft), y: int16(sps.CropTop), width: uint16(x.width), height: uint16(x.height)}
	x.to = rectangle{width: uint16(x.width), height: uint16(x.height)}
	if err := d.d.check("vaCreateConfig", dl.Call(v.createConfig, d.dpy(), profileNone, entrypointVideoProc, 0, 0, uintptr(unsafe.Pointer(&x.config)))); err != nil {
		return nil, err
	}
	if err := d.d.check("vaCreateContext", dl.Call(v.createContext, d.dpy(), uintptr(x.config), uintptr(x.width), uintptr(x.height), 0, 0, 0, uintptr(unsafe.Pointer(&x.context)))); err != nil {
		dl.Call(v.destroyConfig, d.dpy(), uintptr(x.config))
		return nil, err
	}
	return x, nil
}

// closeExporter lets go of the processor and of its surfaces. A frame
// that is lent keeps its memory until it is released.
func (d *Decoder) closeExporter() {
	x, v := d.exp, d.d.va
	if x == nil {
		return
	}
	d.exp = nil
	x.mu.Lock()
	x.closed = true
	for _, out := range x.outs {
		dl.Call(v.destroySurfaces, d.dpy(), uintptr(unsafe.Pointer(&out.surface)), 1)
		if !out.lent {
			unix.Close(out.fd)
		}
	}
	x.outs = nil
	x.mu.Unlock()
	dl.Call(v.destroyContext, d.dpy(), uintptr(x.context))
	dl.Call(v.destroyConfig, d.dpy(), uintptr(x.config))
}

// errAllLent is the error of a decoder whose frames were all kept.
var errAllLent = errors.New("vaapi: every frame of the decoder is lent, and none was released")

// free gives a surface that no frame has, making one when there is
// none.
func (d *Decoder) free(x *exporter) (*exported, error) {
	v := d.d.va
	x.mu.Lock()
	for _, out := range x.outs {
		if !out.lent {
			out.lent = true
			x.mu.Unlock()
			return out, nil
		}
	}
	n := len(x.outs)
	x.mu.Unlock()
	if n >= maxExported {
		return nil, errAllLent
	}
	out := &exported{lent: true}
	format := surfaceAttrib{typ: surfacePixelFmt, flags: surfaceSettable, valueType: genericTypeInt, value: uint64(fourccRGB(ggvd.FormatBGRX))}
	if err := d.d.check("vaCreateSurfaces", dl.Call(v.createSurfaces, d.dpy(), rtFormatRGB32, uintptr(x.width), uintptr(x.height), uintptr(unsafe.Pointer(&out.surface)), 1, uintptr(unsafe.Pointer(&format)), 1)); err != nil {
		return nil, err
	}
	var desc primeDescriptor
	err := d.d.check("vaExportSurfaceHandle", dl.Call(v.exportSurfaceHandle, d.dpy(), uintptr(out.surface), memTypeDRMPrime2, exportReadOnly|exportComposed, uintptr(unsafe.Pointer(&desc))))
	if err == nil && (desc.numObjects != 1 || desc.numLayers != 1 || desc.layers[0].numPlanes != 1) {
		for _, o := range desc.objects[:min(int(desc.numObjects), len(desc.objects))] {
			unix.Close(int(o.fd))
		}
		err = fmt.Errorf("vaapi: a surface of %d buffers and %d layers", desc.numObjects, desc.numLayers)
	}
	if err != nil {
		dl.Call(v.destroySurfaces, d.dpy(), uintptr(unsafe.Pointer(&out.surface)), 1)
		return nil, err
	}
	out.fd = int(desc.objects[0].fd)
	out.dma = ggvd.DMABuf{
		FourCC: desc.layers[0].drmFormat, Modifier: desc.objects[0].modifier,
		Planes: []ggvd.DMABufPlane{{FD: out.fd, Offset: desc.layers[0].offset[0], Stride: desc.layers[0].pitch[0]}},
	}
	x.mu.Lock()
	x.outs = append(x.outs, out)
	x.mu.Unlock()
	return out, nil
}

// export has the GPU convert a decoded picture to red, green and blue,
// and gives that as a frame in GPU memory.
func (d *Decoder) export(p *avc.Picture, sps *avc.SPS) (*ggvd.Frame, error) {
	v := d.d.va
	if d.exp != nil && (d.exp.width != sps.Width() || d.exp.height != sps.Height() || int(d.exp.from.x) != sps.CropLeft || int(d.exp.from.y) != sps.CropTop) {
		d.closeExporter()
	}
	if d.exp == nil {
		x, err := d.openExporter(sps)
		if err != nil {
			return nil, err
		}
		d.exp = x
	}
	x := d.exp
	out, err := d.free(x)
	if err != nil {
		return nil, err
	}
	param := pipelineParam{
		surface: d.surfaces[p.ID], surfaceRegion: &x.from, outputRegion: &x.to,
		surfaceColorStandard: colorStandardBT709, outputBackgroundColor: 0xff000000,
	}
	param.inputColor.colorRange, param.outputColor.colorRange = rangeReduced, rangeFull
	if sps.HasColor {
		if sps.FullRange {
			param.inputColor.colorRange = rangeFull
		}
		if sps.Matrix == 5 || sps.Matrix == 6 {
			param.surfaceColorStandard = colorStandardBT601
		}
	}
	var buffer uint32
	err = d.d.check("vaCreateBuffer", dl.Call(v.createBuffer, d.dpy(), uintptr(x.context), bufProcPipeline, unsafe.Sizeof(param), 1, uintptr(unsafe.Pointer(&param)), uintptr(unsafe.Pointer(&buffer))))
	if err == nil {
		err = d.d.check("vaBeginPicture", dl.Call(v.beginPicture, d.dpy(), uintptr(x.context), uintptr(out.surface)))
		if err == nil {
			err = d.d.check("vaRenderPicture", dl.Call(v.renderPicture, d.dpy(), uintptr(x.context), uintptr(unsafe.Pointer(&buffer)), 1))
			if endErr := d.d.check("vaEndPicture", dl.Call(v.endPicture, d.dpy(), uintptr(x.context))); err == nil {
				err = endErr
			}
		}
		dl.Call(v.destroyBuffer, d.dpy(), uintptr(buffer))
	}
	if err == nil {
		// What takes the frame may read it at once.
		err = d.d.check("vaSyncSurface", dl.Call(v.syncSurface, d.dpy(), uintptr(out.surface)))
	}
	if err != nil {
		x.release(out)
		return nil, err
	}
	f := &ggvd.Frame{Format: ggvd.FormatBGRX, Width: x.width, Height: x.height, DMABuf: &out.dma}
	return f.OnRelease(func(*ggvd.Frame) { x.release(out) }), nil
}
