package auto_test

import (
	"errors"
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
	"github.com/ggstaxx/ggvd/ggvdtest"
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
	dec, err := auto.NewDecoder(ggvd.H264)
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
	if _, err := auto.NewDecoder(ggvd.H264 + 1); !errors.Is(err, ggvd.ErrUnavailable) {
		t.Errorf("a decoder for an unknown codec: %v", err)
	}
}
