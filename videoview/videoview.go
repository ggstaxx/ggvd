// Package videoview shows video frames in a ggui window.
//
// A Video holds the last frame it was shown, and its views draw it. The
// frames come from any goroutine, such as the one a decoder or a capture
// runs on:
//
//	video := videoview.New()
//	go func() {
//		for {
//			frame, err := decoder.Decode(packet())
//			video.Show(frame)
//			frame.Release()
//		}
//	}()
//	return video.View(videoview.Options{})
//
// Show copies the frame. Take does not copy a frame that is in GPU
// memory: the views draw that memory, and the Video releases the frame
// when it is done with it.
package videoview

import (
	"errors"
	"image"
	"sync"

	"github.com/ironpark/ggfx"
	"github.com/ironpark/ggui"

	"github.com/ggstaxx/ggvd"
)

// Options are how a view shows its video.
type Options struct {
	// Fit places the picture in a box of another shape: whole, with the
	// rest of the box empty, unless it says otherwise.
	Fit ggui.ImageFit
	// Alt describes the video for a screen reader. Without one the view
	// is left out of what it reads.
	Alt string
}

// Video is a picture that changes: the last frame it was shown. It may be
// in several views at once, and in none.
type Video struct {
	// showing is held by Show for as long as it runs.
	showing sync.Mutex
	// back is what Show converts into. It is Show's alone.
	back *ggvd.Frame

	// mu guards what follows.
	mu sync.Mutex
	// front is the picture to draw, in RGBA, when held is nil.
	front *ggvd.Frame
	// held is the picture to draw when it is a frame in GPU memory that
	// was taken, and noImport says that the GPU of the window draws none.
	held     *held
	noImport bool
	// direct says that a view drew a frame from its own memory.
	direct bool
	// width and height are the size of the picture, or zero without one.
	width, height int
	// version counts the pictures, for a view to know a new one by.
	version uint64
	views   map[*view]struct{}
}

// New makes a Video with nothing to show yet.
func New() *Video {
	return &Video{views: map[*view]struct{}{}}
}

// Show makes the frame what the views show, from their next paint on. The
// frame is copied, so it stays the caller's, to release. It is in CPU
// memory. Show may be called from any goroutine.
func (v *Video) Show(frame *ggvd.Frame) error {
	if err := frame.Check(); err != nil {
		return err
	}
	if !frame.InMemory() {
		return errors.New("videoview: the frame is not in CPU memory")
	}
	v.showing.Lock()
	defer v.showing.Unlock()
	if v.back == nil || v.back.Width != frame.Width || v.back.Height != frame.Height {
		v.back = ggvd.NewFrame(ggvd.FormatRGBA, frame.Width, frame.Height)
	}
	if err := ggvd.Convert(v.back, frame); err != nil {
		return err
	}
	v.mu.Lock()
	v.front, v.back = v.back, v.front
	v.width, v.height = frame.Width, frame.Height
	old := v.replace(nil)
	v.mu.Unlock()
	old.Release()
	v.wake()
	return nil
}

// Clear takes the picture away: the views show nothing until the next
// frame.
func (v *Video) Clear() {
	v.mu.Lock()
	v.front = nil
	v.width, v.height = 0, 0
	old := v.replace(nil)
	v.mu.Unlock()
	old.Release()
	v.wake()
}

// replace makes h the frame in GPU memory that is shown, or none, and
// counts a new picture. It returns the frame to release for it, if there
// is one, which is done without v.mu. v.mu is held.
func (v *Video) replace(h *held) *ggvd.Frame {
	old := v.held
	v.held = h
	v.version++
	return old.unref()
}

// wake has the views paint again.
func (v *Video) wake() {
	v.mu.Lock()
	views := make([]*view, 0, len(v.views))
	for w := range v.views {
		views = append(views, w)
	}
	v.mu.Unlock()
	for _, w := range views {
		w.port.Post(func(u ggui.UI) { u.Set(w.arrived, u.Peek(w.arrived)+1) })
	}
}

// Size is the size in pixels of the frame shown last, or zero before the
// first.
func (v *Video) Size() (width, height int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.width, v.height
}

// View is a widget that shows the video: as large as its frames, or
// smaller to fit what room there is, and nothing before the first frame.
// In a box of a fixed size the picture is placed as Options.Fit says.
func (v *Video) View(o Options) ggui.Widget {
	// In a component of its own, so that the view ends, and gives up
	// its texture, with whatever build made it: a ggui.View owns no
	// nodes.
	return ggui.Component(func(ggui.Build) ggui.Widget { return v.view(o) })
}

func (v *Video) view(o Options) ggui.Widget {
	return ggui.Custom(func(m *ggui.Mount) *view {
		w := &view{video: v, o: o, port: m.Port(), arrived: ggui.State(0)}
		v.mu.Lock()
		v.views[w] = struct{}{}
		v.mu.Unlock()
		m.OnCleanup(func() {
			v.mu.Lock()
			delete(v.views, w)
			v.mu.Unlock()
			w.drop()
		})
		return w
	})
}

// view is a mounted view of a Video.
type view struct {
	video *Video
	o     Options
	port  ggui.Port
	// arrived counts the frames shown since the view was mounted: what
	// its layout and its paint follow.
	arrived *ggui.StateValue[int]

	// texture holds the picture of version, when it is not nil. It is
	// the memory of a frame itself when external is set.
	texture  *ggfx.Image
	external bool
	version  uint64
}

func (w *view) Layout(lc *ggui.Layout, c ggui.Constraints) ggui.Size {
	lc.Get(w.arrived)
	lc.Present()
	width, height := w.video.Size()
	if width == 0 {
		return c.Constrain(ggui.Size{})
	}
	size := ggui.Sz(float64(width), float64(height))
	if k := min(c.MaxW/size.W, c.MaxH/size.H); k < 1 {
		size = ggui.Sz(size.W*k, size.H*k)
	}
	return c.Constrain(size)
}

func (w *view) Paint(pc *ggui.Paint) {
	pc.Get(w.arrived)
	dst, r := pc.Canvas(), pc.Rect()
	if dst == nil {
		return
	}
	if w.o.Alt != "" {
		dst.Leaf(r, ggui.SemanticsNode{Role: ggui.RoleImage, Name: w.o.Alt})
	}
	// Without a picture to draw on, as in a test, there is no texture.
	if dst.Image == nil || dst.Visible(r).Empty() {
		return
	}
	width, height := w.upload()
	if w.texture == nil {
		return
	}
	place := w.o.Fit.Place(ggui.Sz(float64(width), float64(height)), r)
	if place != r {
		dst = dst.Clip(r)
	}
	dst.DrawImage(w.texture, place, ggui.ImageOptions{Fit: ggui.FitFill})
}

// upload takes the picture of the video to the texture, if it is a new
// one, and returns its size.
func (w *view) upload() (width, height int) {
	v := w.video
	v.mu.Lock()
	if w.texture != nil && w.version == v.version {
		defer v.mu.Unlock()
		return v.width, v.height
	}
	if v.held != nil {
		// A frame the GPU does not take is copied to front here.
		ok, old := w.adopt()
		if ok {
			defer v.mu.Unlock()
			return v.width, v.height
		}
		v.mu.Unlock()
		old.Release()
		v.mu.Lock()
	}
	defer v.mu.Unlock()
	width, height = v.width, v.height
	if v.front == nil || width == 0 || v.held != nil {
		w.drop()
		w.version = v.version
		return 0, 0
	}
	if w.texture != nil && (w.external || w.texture.Bounds().Size() != image.Pt(width, height)) {
		w.drop()
	}
	if w.texture == nil {
		// Out of the atlas, which is not for what changes all the time.
		w.texture = ggfx.NewImageWithOptions(image.Rect(0, 0, width, height), &ggfx.NewImageOptions{Unmanaged: true})
		ggui.AccountTexture(ggui.TextureImages, ggui.ImageBytes(width, height, ggfx.PixelFormatRGBA))
	}
	w.texture.WritePixels(v.front.Planes[0].Data)
	w.version = v.version
	return width, height
}

// drop lets go of the texture.
func (w *view) drop() {
	if w.texture == nil {
		return
	}
	size := w.texture.Bounds().Size()
	w.texture.Deallocate()
	w.texture = nil
	if w.external {
		// The memory belongs to a frame, and goes back with it.
		w.external = false
		return
	}
	ggui.AccountTexture(ggui.TextureImages, -ggui.ImageBytes(size.X, size.Y, ggfx.PixelFormatRGBA))
}
