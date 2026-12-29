package ggvd

import (
	"errors"
	"fmt"
	"time"
)

// Plane is one plane of a frame in CPU memory.
type Plane struct {
	// Data holds the rows of the plane, each Stride bytes after the one
	// before it. The last row may end where its pixels end.
	Data []byte
	// Stride is the number of bytes from one row to the next.
	Stride int
}

// DMABufPlane is one plane of a frame in GPU memory.
type DMABufPlane struct {
	// FD is a DMA-BUF file descriptor. Planes may share one.
	FD     int
	Offset uint32
	Stride uint32
}

// DMABuf is a frame in GPU memory, as Linux passes it between processes
// and devices: file descriptors and where the planes are in them.
type DMABuf struct {
	// FourCC is the DRM format code of the buffer, which may be a format
	// PixelFormat has no name for.
	FourCC uint32
	// Modifier is the DRM format modifier of the buffer: how the device
	// that made it arranges its memory.
	Modifier uint64
	Planes   []DMABufPlane
}

// Frame is one picture. Its pixels are in Planes, in CPU memory, or in
// DMABuf or CVPixelBuffer, in memory that the GPU shares, and a frame may
// have several of them.
//
// A frame belongs to whoever made it, and is lent: Release gives it back.
// Until then the frame and its memory stay as they are. What takes a
// frame, such as [Encoder.Encode], does not keep it after it returns, and
// does not release it.
type Frame struct {
	Format        PixelFormat
	Width, Height int
	// Planes are the planes of the frame in CPU memory, Format.Planes()
	// of them. They are empty when the frame is in GPU memory alone.
	Planes [3]Plane
	// DMABuf is the frame in GPU memory, or nil.
	DMABuf *DMABuf
	// CVPixelBuffer is the frame as macOS holds it, a CVPixelBufferRef,
	// or zero. What macOS captures and decodes comes in one, and its
	// encoder takes one without a copy. It is the whole buffer: a frame
	// that is a part of a buffer has none.
	CVPixelBuffer uintptr
	// Color is how a luma and chroma frame is to be read.
	Color Color
	// PTS is when the frame is to be shown, or was captured, counted from
	// a moment its source chooses. Only differences between the times of
	// one source mean anything.
	PTS time.Duration

	release func(*Frame)
}

// NewFrame makes a frame of the format and size in CPU memory, with every
// byte zero. Its Release does nothing: the garbage collector frees it.
func NewFrame(format PixelFormat, width, height int) *Frame {
	if format.Planes() == 0 {
		panic("ggvd: NewFrame of " + format.String())
	}
	if width <= 0 || height <= 0 {
		panic(fmt.Sprintf("ggvd: NewFrame of %dx%d", width, height))
	}
	f := &Frame{Format: format, Width: width, Height: height}
	total := 0
	for i := range format.Planes() {
		stride, rows := format.planeSize(i, width, height)
		total += stride * rows
	}
	buf := make([]byte, total)
	for i := range format.Planes() {
		stride, rows := format.planeSize(i, width, height)
		f.Planes[i] = Plane{Data: buf[: stride*rows : stride*rows], Stride: stride}
		buf = buf[stride*rows:]
	}
	return f
}

// OnRelease has Release call fn, once, with the frame. It is for what
// makes frames: a source or a decoder that takes its buffers back. It
// returns the frame.
func (f *Frame) OnRelease(fn func(*Frame)) *Frame {
	f.release = fn
	return f
}

// Release gives the frame back to what made it. The frame and its memory
// are not to be used after. Releasing a frame twice, or a nil frame, does
// nothing.
func (f *Frame) Release() {
	if f == nil || f.release == nil {
		return
	}
	fn := f.release
	f.release = nil
	fn(f)
}

// InMemory reports whether the pixels of the frame are in CPU memory.
func (f *Frame) InMemory() bool { return f.Planes[0].Data != nil }

// Check returns an error unless the frame has a size, a format, and
// planes in CPU memory large enough for them, or a DMABuf or a
// CVPixelBuffer.
func (f *Frame) Check() error {
	if f == nil {
		return errors.New("ggvd: nil frame")
	}
	if f.Width <= 0 || f.Height <= 0 {
		return fmt.Errorf("ggvd: frame of %dx%d", f.Width, f.Height)
	}
	if !f.InMemory() {
		if f.CVPixelBuffer == 0 && (f.DMABuf == nil || len(f.DMABuf.Planes) == 0) {
			return errors.New("ggvd: frame without pixels")
		}
		return nil
	}
	n := f.Format.Planes()
	if n == 0 {
		return fmt.Errorf("ggvd: frame of format %v in memory", f.Format)
	}
	for i := range n {
		stride, rows := f.Format.planeSize(i, f.Width, f.Height)
		p := f.Planes[i]
		if p.Stride < stride {
			return fmt.Errorf("ggvd: plane %d has stride %d, needs %d", i, p.Stride, stride)
		}
		if need := p.Stride*(rows-1) + stride; len(p.Data) < need {
			return fmt.Errorf("ggvd: plane %d has %d bytes, needs %d", i, len(p.Data), need)
		}
	}
	return nil
}
