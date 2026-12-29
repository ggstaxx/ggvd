package openh264_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/openh264"
)

// library skips the test unless the library is there.
func library(t testing.TB) {
	t.Helper()
	version, path, err := openh264.Version()
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no OpenH264: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("OpenH264 %s from %s", version, path)
}

func TestRoundTrip(t *testing.T) {
	library(t)
	for _, profile := range []openh264.Profile{openh264.ConstrainedBaseline, openh264.High} {
		const w, h = 640, 360
		enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 1_500_000}, openh264.EncoderOptions{Profile: profile})
		if err != nil {
			t.Fatal(err)
		}
		dec, err := openh264.NewDecoder(openh264.DecoderOptions{})
		if err != nil {
			t.Fatal(err)
		}
		src, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
		for n := range 30 {
			ggvdtest.Draw(src, n)
			src.PTS = time.Duration(n) * time.Second / 30
			pkt, err := enc.Encode(src)
			if err != nil {
				t.Fatal(err)
			}
			if pkt.Key != (n == 0) {
				t.Errorf("profile %d, frame %d: key is %v", profile, n, pkt.Key)
			}
			if pkt.PTS != src.PTS {
				t.Errorf("frame %d: the packet has time %v", n, pkt.PTS)
			}
			f, err := dec.Decode(pkt)
			if err != nil {
				t.Fatalf("profile %d, frame %d of %d bytes: %v", profile, n, len(pkt.Data), err)
			}
			// The time of a picture says which it is: versions 2.4 of
			// the library give those of High profile one frame late.
			if f == nil && n == 0 && profile == openh264.High {
				continue
			}
			if f == nil {
				t.Fatalf("frame %d: no picture", n)
			}
			k := int((f.PTS*30 + time.Second/2) / time.Second)
			if k != n && k != n-1 {
				t.Fatalf("frame %d: a picture of time %v", n, f.PTS)
			}
			ggvdtest.Draw(src, k)
			if f.Width != w || f.Height != h || f.Format != ggvd.FormatI420 {
				t.Fatalf("frame %d: decoded %v %dx%d at %v", n, f.Format, f.Width, f.Height, f.PTS)
			}
			if err := ggvd.Convert(back, f); err != nil {
				t.Fatal(err)
			}
			f.Release()
			if got := ggvdtest.Number(back); got != k {
				t.Errorf("frame %d: decoded picture %d at the time of picture %d", n, got, k)
			}
			if psnr := ggvdtest.PSNR(src, back); psnr < 28 {
				t.Errorf("profile %d, frame %d: PSNR %.1f dB", profile, n, psnr)
			}
		}
		enc.Close()
		dec.Close()
	}
}

func TestForceKeyFrame(t *testing.T) {
	library(t)
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: 320, Height: 240}, openh264.EncoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	src := ggvd.NewFrame(ggvd.FormatBGRX, 320, 240)
	for n := range 12 {
		if n == 7 {
			enc.ForceKeyFrame()
		}
		ggvdtest.Draw(src, n)
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		if want := n == 0 || n == 7; pkt.Key != want {
			t.Errorf("frame %d: key is %v", n, pkt.Key)
		}
	}
}

func TestKeyInterval(t *testing.T) {
	library(t)
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: 320, Height: 240, KeyInterval: 5}, openh264.EncoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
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

// rate codes frames of squares that change, which take all the bits they are
// given, and returns the bits a second of the last two thirds.
func rate(t *testing.T, enc ggvd.Encoder, w, h, from, to int) int {
	src := ggvd.NewFrame(ggvd.FormatI420, w, h)
	bits, counted := 0, 0
	for n := from; n < to; n++ {
		// Squares of eight pixels, each of a shade of its own that
		// changes with every frame.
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
	library(t)
	const w, h = 640, 360
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 2_000_000, Content: ggvd.ContentCamera}, openh264.EncoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	high := rate(t, enc, w, h, 0, 90)
	if err := enc.SetBitrate(500_000); err != nil {
		t.Fatal(err)
	}
	low := rate(t, enc, w, h, 90, 180)
	t.Logf("%d bits a second at 2000000, %d at 500000", high, low)
	if high < 1_400_000 || high > 2_800_000 {
		t.Errorf("%d bits a second for 2000000", high)
	}
	if low < 300_000 || low > 800_000 {
		t.Errorf("%d bits a second for 500000", low)
	}
}

func TestLostPacketNeedsKeyFrame(t *testing.T) {
	library(t)
	const w, h = 320, 240
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h}, openh264.EncoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := openh264.NewDecoder(openh264.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	src := ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	for n := range 12 {
		if n == 8 {
			enc.ForceKeyFrame()
		}
		ggvdtest.Draw(src, n)
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		if n == 3 {
			continue // lost
		}
		f, err := dec.Decode(pkt)
		switch {
		case n > 3 && n < 8:
			if !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
				t.Errorf("frame %d after a lost one: error %v, frame %v", n, err, f != nil)
			}
		case err != nil || f == nil:
			t.Errorf("frame %d: error %v, frame %v", n, err, f != nil)
		}
		f.Release()
	}
}

func TestRefusesOddSize(t *testing.T) {
	if _, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: 321, Height: 240}, openh264.EncoderOptions{}); err == nil {
		t.Fatal("no error for an odd width")
	}
}
