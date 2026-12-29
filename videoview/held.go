package videoview

import (
	"errors"
	"slices"

	"github.com/ironpark/ggfx"
	"github.com/ironpark/ggfx/host"

	"github.com/ggstaxx/ggvd"
)

// modifierInvalid is DRM_FORMAT_MOD_INVALID: a buffer whose arrangement
// is not said, which cannot be drawn.
const modifierInvalid = 0x00ffffffffffffff

// held is a frame in GPU memory that a Video took.
type held struct {
	frame *ggvd.Frame
	// refs counts what uses the frame: the Video while the frame is its
	// picture, and each texture of a view that is the frame. The mutex
	// of the Video guards it.
	refs int
}

// unref takes one use away, and returns the frame when that was the
// last, to be released without the mutex of the Video, which is held.
func (h *held) unref() *ggvd.Frame {
	if h == nil {
		return nil
	}
	h.refs--
	if h.refs > 0 {
		return nil
	}
	return h.frame
}

// Take makes the frame what the views show, as Show does, and takes the
// frame: the Video releases it, and the caller does not. A frame with a
// DMA-BUF of red, green and blue is not copied. The views draw its
// memory, and the frame is released when another has taken its place and
// the GPU is done with it, so what made the frame must lend several at a
// time. Any other frame, and every frame once the GPU of the window has
// refused one, is copied and released at once.
//
// Take may be called from any goroutine.
func (v *Video) Take(frame *ggvd.Frame) error {
	if err := frame.Check(); err != nil {
		frame.Release()
		return err
	}
	v.mu.Lock()
	if v.noImport || !drawable(frame) {
		v.mu.Unlock()
		err := v.Show(frame)
		frame.Release()
		return err
	}
	v.width, v.height = frame.Width, frame.Height
	old := v.replace(&held{frame: frame, refs: 1})
	v.mu.Unlock()
	old.Release()
	v.wake()
	return nil
}

// Direct reports whether a view has drawn a frame that was taken from
// the memory of the frame itself, and none was copied since. It tells
// whether Take spares the copy in this window: with ggfx that needs its
// Vulkan driver.
func (v *Video) Direct() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.direct
}

// DrawsDMABuf reports whether windows draw frames in GPU memory as they
// are, which says whether to ask a decoder or a capture for such frames.
// It is false before the application has a window that has drawn, and
// with ggfx it is true with its Vulkan driver alone. It may be called
// from any goroutine.
func DrawsDMABuf() bool { return host.QueryVulkanDRMInfo().Available }

// drawable reports whether a frame may be one that a GPU draws from its
// own memory.
func drawable(frame *ggvd.Frame) bool {
	d := frame.DMABuf
	return d != nil && len(d.Planes) == 1 && d.Modifier != modifierInvalid && opaque(d.FourCC) != 0
}

// opaque is the DRM format that reads a buffer of red, green and blue
// without its alpha, or zero for another format. A screen has no alpha
// that means anything.
func opaque(fourcc uint32) uint32 {
	const (
		xr24 = 'X' | 'R'<<8 | '2'<<16 | '4'<<24
		ar24 = 'A' | 'R'<<8 | '2'<<16 | '4'<<24
		xb24 = 'X' | 'B'<<8 | '2'<<16 | '4'<<24
		ab24 = 'A' | 'B'<<8 | '2'<<16 | '4'<<24
	)
	switch fourcc {
	case xr24, ar24:
		return xr24
	case xb24, ab24:
		return xb24
	}
	return 0
}

// adopt makes the frame the Video holds the texture of the view. When
// the GPU does not take it, the frame is copied to be the picture of the
// Video as Show would have, no frame is taken as it is again, and ok is
// false. release is a frame to release without the mutex of the Video,
// which is held. It runs where the window draws.
func (w *view) adopt() (ok bool, release *ggvd.Frame) {
	v, h := w.video, w.video.held
	if img, err := w.importFrame(h); err == nil {
		h.refs++
		w.drop()
		w.texture, w.external, w.version = img, true, v.version
		v.direct = true
		return true, nil
	}
	v.noImport = true
	v.direct = false
	v.held = nil
	v.front = nil
	if h.frame.InMemory() {
		front := ggvd.NewFrame(ggvd.FormatRGBA, h.frame.Width, h.frame.Height)
		if ggvd.Convert(front, h.frame) == nil {
			v.front = front
		}
	}
	if v.front == nil {
		v.width, v.height = 0, 0
	}
	return false, h.unref()
}

// importFrame makes an image of the memory of a frame. The frame has one
// use more for as long as the image lives.
func (w *view) importFrame(h *held) (*ggfx.Image, error) {
	v, f := w.video, h.frame
	d := f.DMABuf
	fourcc := opaque(d.FourCC)
	info := host.QueryVulkanDRMInfo()
	if !slices.Contains(info.Modifiers[fourcc], d.Modifier) {
		return nil, errors.New("videoview: the GPU of the window does not draw the buffer")
	}
	plane := d.Planes[0]
	return ggfx.NewExternalDMABufImage(ggfx.DMABufDesc{
		Width: f.Width, Height: f.Height, FourCC: fourcc,
		Planes: []ggfx.DMABufPlane{{FD: plane.FD, Stride: plane.Stride, Offset: plane.Offset, Modifier: d.Modifier}},
	}, func() {
		v.mu.Lock()
		done := h.unref()
		v.mu.Unlock()
		done.Release()
	})
}
