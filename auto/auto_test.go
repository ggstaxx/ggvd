package auto_test

import (
	"errors"
	"os"
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/vaapi"
)

func TestEncodeDecode(t *testing.T) {
	const w, h = 640, 368
	enc, err := auto.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	src, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	for n := range 5 {
		ggvdtest.Draw(src, n)
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		f, err := dec.Decode(pkt)
		if err != nil || f == nil {
			t.Fatalf("frame %d: %v, %v", n, f, err)
		}
		if err := ggvd.Convert(back, f); err != nil {
			t.Fatal(err)
		}
		f.Release()
		if got := ggvdtest.Number(back); got != n {
			t.Errorf("frame %d: decoded picture %d", n, got)
		}
	}
}

func TestNoOtherCodec(t *testing.T) {
	if _, err := auto.NewEncoder(ggvd.EncoderConfig{Codec: ggvd.H264 + 1, Width: 320, Height: 240}); !errors.Is(err, ggvd.ErrUnavailable) {
		t.Errorf("an encoder for an unknown codec: %v", err)
	}
	if _, err := auto.NewDecoder(ggvd.H264+1, auto.DecoderOptions{}); !errors.Is(err, ggvd.ErrUnavailable) {
		t.Errorf("a decoder for an unknown codec: %v", err)
	}
}

// A stream with B frames, which the GPU decoder of this library refuses,
// is decoded all the same once a key frame has come again.
func TestDecoderFallsBack(t *testing.T) {
	data, err := os.ReadFile("../internal/avc/testdata/bframes.264")
	if err != nil {
		t.Fatal(err)
	}
	// Without a decoder on the GPU there is nothing to fall back from.
	hard, err := vaapi.NewDecoder(vaapi.DecoderOptions{})
	if err != nil {
		t.Skip(err)
	}
	hard.Close()
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	// The stream as one packet a picture, sent three times over: each
	// time it begins with its one key frame.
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
	packets = append(packets, cur)
	pictures, last := 0, 0
	for round := range 3 {
		for _, p := range packets {
			f, err := dec.Decode(ggvd.Packet{Data: p})
			if err != nil && !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
				t.Fatalf("round %d: %v", round, err)
			}
			if f == nil {
				continue
			}
			if f.Width != 130 || f.Height != 98 {
				t.Fatalf("a picture of %dx%d", f.Width, f.Height)
			}
			f.Release()
			pictures++
			if round == 2 {
				last++
			}
		}
	}
	// The last round is decoded by the processor, which holds pictures
	// back to put B frames in order, and gives those of the round
	// before with it: none is lost.
	if last < len(packets)-2 {
		t.Errorf("%d pictures of %d in the last round, %d in all", last, len(packets), pictures)
	}
}
