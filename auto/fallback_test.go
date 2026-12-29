package auto_test

import (
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
	"github.com/ggstaxx/ggvd/videotoolbox"
)

// pictures cuts a stream into packets of a picture each.
func pictures(data []byte) [][]byte {
	var packets [][]byte
	var cur []byte
	slices := false
	for unit := range h264.Units(data) {
		k := h264.Type(unit)
		slice := k == h264.Slice || k == h264.IDR
		if slices && (!slice || unit[1]&0x80 != 0) {
			packets, cur, slices = append(packets, cur), nil, false
		}
		cur = append(append(cur, 0, 0, 0, 1), unit...)
		slices = slices || slice
	}
	return append(packets, cur)
}

// gpu skips a test on a machine without a decoder on the GPU or without
// OpenH264: there is nothing to go between.
func gpu(t *testing.T) {
	t.Helper()
	hard, err := vaapi.NewDecoder(vaapi.DecoderOptions{})
	if err != nil {
		mac, macErr := videotoolbox.NewDecoder(videotoolbox.DecoderOptions{})
		if macErr != nil {
			t.Skip(errors.Join(err, macErr))
		}
		mac.Close()
	} else {
		hard.Close()
	}
	soft, err := openh264.NewDecoder(openh264.DecoderOptions{})
	if err != nil {
		t.Skip(err)
	}
	soft.Close()
}

// both skips a test on a machine without VA-API or without OpenH264.
func both(t *testing.T) {
	t.Helper()
	hard, err := vaapi.NewDecoder(vaapi.DecoderOptions{})
	if err != nil {
		t.Skip(err)
	}
	hard.Close()
	soft, err := openh264.NewDecoder(openh264.DecoderOptions{})
	if err != nil {
		t.Skip(err)
	}
	soft.Close()
}

// coded is a stream of some pictures of a size, as OpenH264 encodes
// them: a key frame, and pictures that refer to the one before.
func coded(t *testing.T, width, height, n int) [][]byte {
	t.Helper()
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: width, Height: height, FrameRate: 30, Bitrate: 1_000_000}, openh264.EncoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	var out [][]byte
	for i := range n {
		ggvdtest.Draw(in, i)
		pkt, err := enc.Encode(in)
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt.Data) == 0 {
			t.Fatalf("picture %d was left out", i)
		}
		out = append(out, slices.Clone(pkt.Data))
	}
	return out
}

// TestBackToTheGPU holds that a stream too large for the decoder of the
// GPU costs it only as long as it lasts: the processor decodes it, and
// the GPU decodes again from the key frame of a stream that it takes.
// The two are told apart by their frames, which the GPU gives as NV12
// and the processor as I420.
func TestBackToTheGPU(t *testing.T) {
	gpu(t)
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{MaxWidth: 320, MaxHeight: 240})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	large, small := coded(t, 640, 480, 5), coded(t, 320, 240, 5)
	for round, c := range []struct {
		packets [][]byte
		width   int
		format  ggvd.PixelFormat
	}{
		{small, 320, ggvd.FormatNV12},
		{large, 640, ggvd.FormatI420},
		{small, 320, ggvd.FormatNV12},
		{large, 640, ggvd.FormatI420},
		{large, 640, ggvd.FormatI420},
		{small, 320, ggvd.FormatNV12},
	} {
		for i, p := range c.packets {
			f, err := dec.Decode(ggvd.Packet{Data: p})
			if err != nil {
				t.Fatalf("round %d, packet %d: %v", round, i, err)
			}
			if f == nil {
				t.Fatalf("round %d, packet %d: no picture", round, i)
			}
			if f.Width != c.width || f.Format != c.format {
				t.Errorf("round %d, packet %d: a picture %d wide in %v, want %d in %v", round, i, f.Width, f.Format, c.width, c.format)
			}
			f.Release()
		}
	}
}

// TestNeitherDecodes holds that a stream that no decoder takes, one of
// fields here (testdata/interlaced.264, made by x264), is refused as unsupported, and not answered with
// requests for key frames without end; and that a stream that can be
// decoded is, after it.
func TestNeitherDecodes(t *testing.T) {
	both(t)
	data, err := os.ReadFile("testdata/interlaced.264")
	if err != nil {
		t.Fatal(err)
	}
	fields := pictures(data)
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	var line []byte
	keys, last := 0, byte(0)
	for round := range 3 {
		for i, p := range fields {
			if h264.IsKey(p) {
				keys++
			}
			f, err := dec.Decode(ggvd.Packet{Data: p})
			switch {
			case errors.Is(err, ggvd.ErrUnsupported):
				last = 'u'
			case errors.Is(err, ggvd.ErrKeyFrameNeeded):
				last = 'k'
				// A caller asks for a key frame at each of these. After
				// the second key frame that failed there are to be none.
				if keys > 2 {
					t.Errorf("round %d, packet %d, after %d key frames: %v", round, i, keys, err)
				}
			case err != nil:
				t.Fatalf("round %d, packet %d: %v", round, i, err)
			case f != nil:
				last = 'P'
				f.Release()
				t.Errorf("round %d, packet %d: a picture of a stream of fields", round, i)
			default:
				last = '.'
			}
			line = append(line, last)
		}
		line = append(line, ' ')
	}
	t.Logf("%d packets a round, %d key frames: %s", len(fields), keys, line)
	if last != 'u' {
		t.Errorf("the last packet was answered with %q, want unsupported", last)
	}
	// A stream that the GPU decodes.
	for i, p := range coded(t, 320, 240, 4) {
		f, err := dec.Decode(ggvd.Packet{Data: p})
		if err != nil || f == nil {
			t.Fatalf("packet %d of a stream after it: %v", i, err)
		}
		if f.Format != ggvd.FormatNV12 {
			t.Errorf("packet %d of a stream after it: a picture in %v", i, f.Format)
		}
		f.Release()
	}
}
