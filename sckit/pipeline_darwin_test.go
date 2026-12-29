//go:build darwin && (amd64 || arm64)

package sckit

import (
	"errors"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/videotoolbox"
)

// TestEncodeWhatIsCaptured captures the display with the window of the
// test on it, has VideoToolbox encode each frame from the buffer of the
// system, without a copy, decodes the packets, and holds that each
// picture has the color the window had in the frame.
func TestEncodeWhatIsCaptured(t *testing.T) {
	w := startFixture(t)
	displays, err := Displays()
	if err != nil {
		t.Fatal(err)
	}
	d := displays[0]
	if d.PixelWidth%2 != 0 || d.PixelHeight%2 != 0 {
		t.Skipf("a display of %dx%d", d.PixelWidth, d.PixelHeight)
	}
	scale := d.PixelWidth / d.Width
	enc, err := videotoolbox.NewEncoder(ggvd.EncoderConfig{Width: d.PixelWidth, Height: d.PixelHeight, FrameRate: 30, Bitrate: 4_000_000}, videotoolbox.EncoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no encoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := videotoolbox.NewDecoder(videotoolbox.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	s, err := Open(Options{Display: d.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x, y := (w.X-d.X+w.Width/2)*scale, (w.Y-d.Y+w.Height/2)*scale
	back := ggvd.NewFrame(ggvd.FormatBGRX, d.PixelWidth, d.PixelHeight)
	var o order
	var encode, longest time.Duration
	bytes, wrong := 0, 0
	for start := time.Now(); time.Since(start) < 3*time.Second; {
		f := read(t, s)
		if f.CVPixelBuffer == 0 {
			t.Fatal("a frame of the display without its buffer of the system")
		}
		want := colorAt(f, x, y)
		// The planes are not what is encoded: the buffer is.
		whole := &ggvd.Frame{Format: f.Format, Width: f.Width, Height: f.Height, PTS: f.PTS, CVPixelBuffer: f.CVPixelBuffer}
		began := time.Now()
		pkt, err := enc.Encode(whole)
		took := time.Since(began)
		f.Release()
		if err != nil {
			t.Fatalf("frame %d: %v", o.frames, err)
		}
		encode += took
		longest = max(longest, took)
		if len(pkt.Data) == 0 {
			t.Fatalf("frame %d was left out", o.frames)
		}
		bytes += len(pkt.Data)
		out, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("frame %d: decoding: %v", o.frames, err)
		}
		if out == nil {
			continue
		}
		if err := ggvd.Convert(back, out); err != nil {
			t.Fatal(err)
		}
		out.Release()
		got := colorAt(back, x, y)
		if got != want {
			p := back.Planes[0].Data[y*back.Planes[0].Stride+x*4:]
			if wrong++; wrong < 4 {
				t.Errorf("frame %d: the window is color %d (%d %d %d) after the codec, and %d as captured", o.frames, got, p[2], p[1], p[0], want)
			}
		}
		// The encoder takes its time over its first frame, and the
		// frames of that time are not captured: a color may be left
		// out there.
		if o.frames > 0 && got != o.last {
			o.changes++
		}
		o.last = got
		o.frames++
	}
	t.Logf("encoder %q, hardware %v: %d frames of %dx%d from the buffers of the system, %d changes of color, %d kbit/s, %v a frame to encode (the longest %v)",
		enc.Name(), enc.Hardware(), o.frames, d.PixelWidth, d.PixelHeight, o.changes, bytes*8/3/1000, (encode / time.Duration(max(o.frames, 1))).Round(100*time.Microsecond), longest.Round(100*time.Microsecond))
	// A machine that is busy with other tests encodes fewer frames.
	if o.changes < 4 {
		t.Errorf("%d changes of color in 3 s", o.changes)
	}
}
