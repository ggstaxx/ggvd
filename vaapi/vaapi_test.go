package vaapi_test

import (
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
)

// encoder makes an encoder, or skips the test on a machine without one.
func encoder(t *testing.T, cfg ggvd.EncoderConfig, o vaapi.EncoderOptions) *vaapi.Encoder {
	t.Helper()
	enc, err := vaapi.NewEncoder(cfg, o)
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no VA-API encoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { enc.Close() })
	return enc
}

// decoder makes the decoder that checks what the encoder wrote, or skips
// the test.
func decoder(t *testing.T) ggvd.Decoder {
	t.Helper()
	dec, err := openh264.NewDecoder(openh264.DecoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no decoder to check with: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dec.Close() })
	return dec
}

func TestEncode(t *testing.T) {
	for _, c := range []struct {
		name    string
		profile vaapi.Profile
		w, h    int
		// cpu has the pixels converted on the processor, and not by
		// the GPU.
		cpu bool
	}{
		{"constrained baseline", vaapi.ConstrainedBaseline, 640, 368, false},
		{"main", vaapi.Main, 640, 368, false},
		{"high", vaapi.High, 640, 368, false},
		// A size that is not whole macroblocks is cropped.
		{"cropped", vaapi.High, 642, 362, false},
		{"converted on the processor", vaapi.High, 640, 368, true},
		{"cropped, converted on the processor", vaapi.High, 642, 362, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			enc := encoder(t, ggvd.EncoderConfig{Width: c.w, Height: c.h, Bitrate: 2_000_000}, vaapi.EncoderOptions{Profile: c.profile, ConvertOnCPU: c.cpu})
			dec := decoder(t)
			src, back := ggvd.NewFrame(ggvd.FormatBGRX, c.w, c.h), ggvd.NewFrame(ggvd.FormatBGRX, c.w, c.h)
			for n := range 40 {
				if n == 25 {
					enc.ForceKeyFrame()
				}
				ggvdtest.Draw(src, n)
				src.PTS = time.Duration(n) * time.Second / 30
				pkt, err := enc.Encode(src)
				if err != nil {
					t.Fatalf("frame %d: %v", n, err)
				}
				if want := n == 0 || n == 25; pkt.Key != want {
					t.Errorf("frame %d: key is %v", n, pkt.Key)
				}
				if sps, pps := h264.ParameterSets(pkt.Data); h264.IsKey(pkt.Data) != pkt.Key || (sps != nil && pps != nil) != pkt.Key {
					t.Errorf("frame %d: a key frame is one with parameter sets and a picture to start at", n)
				}
				if pkt.PTS != src.PTS {
					t.Errorf("frame %d: the packet has time %v", n, pkt.PTS)
				}
				f, err := dec.Decode(pkt)
				if err != nil {
					t.Fatalf("frame %d: %v", n, err)
				}
				if f == nil {
					t.Fatalf("frame %d: no picture", n)
				}
				if f.Width != c.w || f.Height != c.h {
					t.Fatalf("frame %d: decoded %dx%d", n, f.Width, f.Height)
				}
				if err := ggvd.Convert(back, f); err != nil {
					t.Fatal(err)
				}
				f.Release()
				if got := ggvdtest.Number(back); got != n {
					t.Errorf("frame %d: decoded picture %d", n, got)
				}
				// A wrong matrix or range of colours would show here.
				if psnr := ggvdtest.PSNR(src, back); psnr < 30 {
					t.Errorf("frame %d: PSNR %.1f dB", n, psnr)
				}
			}
		})
	}
}

// rate codes frames of squares that change, which take all the bits they
// are given, and returns the bits a second of the last two thirds.
func rate(t *testing.T, enc ggvd.Encoder, w, h, from, to int) int {
	src := ggvd.NewFrame(ggvd.FormatI420, w, h)
	bits, counted := 0, 0
	for n := from; n < to; n++ {
		for y := range h {
			row := src.Planes[0].Data[y*src.Planes[0].Stride:][:w]
			for x := range row {
				v := uint32(n*7919+y/8*131+x/8) * 2654435761
				row[x] = uint8(v >> 24)
			}
		}
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		if n >= from+(to-from)/3 {
			bits += 8 * len(pkt.Data)
			counted++
		}
	}
	return bits * 30 / counted
}

func TestSetBitrate(t *testing.T) {
	const w, h = 640, 368
	enc := encoder(t, ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 2_000_000}, vaapi.EncoderOptions{})
	high := rate(t, enc, w, h, 0, 120)
	if err := enc.SetBitrate(500_000); err != nil {
		t.Fatal(err)
	}
	low := rate(t, enc, w, h, 120, 240)
	t.Logf("%d bits a second at 2000000, %d at 500000", high, low)
	if high < 1_400_000 || high > 2_800_000 {
		t.Errorf("%d bits a second for 2000000", high)
	}
	if low < 300_000 || low > 800_000 {
		t.Errorf("%d bits a second for 500000", low)
	}
}

func TestKeyInterval(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: 320, Height: 240, KeyInterval: 5}, vaapi.EncoderOptions{})
	src := ggvd.NewFrame(ggvd.FormatBGRX, 320, 240)
	for n := range 12 {
		ggvdtest.Draw(src, n)
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		if pkt.Key != (n%5 == 0) {
			t.Errorf("frame %d: key is %v", n, pkt.Key)
		}
	}
}

func TestRefusesOddSize(t *testing.T) {
	_, err := vaapi.NewEncoder(ggvd.EncoderConfig{Width: 321, Height: 240}, vaapi.EncoderOptions{})
	if runtime.GOOS != "linux" && errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err == nil || errors.Is(err, ggvd.ErrUnavailable) {
		t.Fatalf("an odd width gives %v", err)
	}
}
