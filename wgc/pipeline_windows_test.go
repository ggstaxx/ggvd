//go:build windows && (amd64 || arm64)

package wgc

import (
	"errors"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
)

// TestEncodeWhatIsCaptured captures the window of the test, encodes
// each frame with the encoder that the system has, decodes the packets,
// and holds that each picture has the color the window had in the
// frame.
func TestEncodeWhatIsCaptured(t *testing.T) {
	w := show(t)
	enc, err := auto.NewEncoder(ggvd.EncoderConfig{Width: w.Width, Height: w.Height, FrameRate: 30, Bitrate: 1_500_000})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no encoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	s, err := Open(Options{Window: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x, y := w.Width/2, w.Height/2
	back := ggvd.NewFrame(ggvd.FormatBGRX, w.Width, w.Height)
	var o order
	var encode, longest time.Duration
	bytes, wrong, pictures := 0, 0, 0
	for start := time.Now(); time.Since(start) < 3*time.Second; {
		f := read(t, s)
		want := colorAt(f, x, y)
		began := time.Now()
		pkt, err := enc.Encode(f)
		took := time.Since(began)
		f.Release()
		if err != nil {
			t.Fatalf("frame %d: %v", o.frames, err)
		}
		encode += took
		longest = max(longest, took)
		if len(pkt.Data) == 0 {
			continue
		}
		bytes += len(pkt.Data)
		out, err := dec.Decode(pkt)
		if err != nil {
			t.Fatalf("frame %d: decoding: %v", o.frames, err)
		}
		if out == nil {
			continue
		}
		pictures++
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
		back.PTS = time.Duration(o.frames+1) * time.Millisecond
		o.add(t, back, got)
	}
	t.Logf("%d pictures of %dx%d, %d changes of color, %d kbit/s, %v a frame to encode (the longest %v)",
		pictures, w.Width, w.Height, o.changes, bytes*8/3/1000, (encode / time.Duration(max(o.frames, 1))).Round(100*time.Microsecond), longest.Round(100*time.Microsecond))
	if o.changes < 8 {
		t.Errorf("%d changes of color in 3 s", o.changes)
	}
}
