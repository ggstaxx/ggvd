package openh264_test

import (
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/openh264"
)

// burst codes 75 pictures of a screen, the first of them under a texture
// that fades out when hard is set, as a wallpaper does under a surface
// that the compositor fades in. It returns the key frames, and how close
// the last fifteen pictures are to what was drawn.
func burst(t *testing.T, hard bool, o openh264.EncoderOptions) (keys int, psnr float64) {
	const w, h = 1920, 1080
	enc, err := openh264.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h, FrameRate: 30, Bitrate: 6_000_000}, o)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := openh264.NewDecoder(openh264.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	src, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	const fade, frames, last = 6, 75, 15
	for i := range frames {
		ggvdtest.Draw(src, i)
		if hard && i < fade {
			d := src.Planes[0].Data
			for j := range d {
				x, y := j/4%w, j/4/w
				v := uint8((x*x/7 + y*y/5 + x*y/11) * 37)
				d[j] = uint8((int(d[j])*i + int(v)*(fade-i)) / fade)
			}
		}
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		if pkt.Key {
			keys++
		}
		out, err := dec.Decode(pkt)
		if err != nil || out == nil {
			t.Fatalf("frame %d: %v, %v", i, out, err)
		}
		if i >= frames-last {
			if err := ggvd.Convert(back, out); err != nil {
				t.Fatal(err)
			}
			psnr += ggvdtest.PSNR(src, back) / last
		}
		out.Release()
	}
	return keys, psnr
}

// After a burst of costly frames the library gives seconds of poor
// pictures. The encoder forces a key frame, once, and they are good
// again.
func TestRecoversAfterABurst(t *testing.T) {
	library(t)
	keys, psnr := burst(t, true, openh264.EncoderOptions{})
	t.Logf("after a burst: %d key frames, and the pictures of the third second are %.1f dB from what was drawn", keys, psnr)
	if keys != 2 {
		t.Errorf("%d key frames, want the first and one that was forced", keys)
	}
	if psnr < 36 {
		t.Errorf("the pictures are %.1f dB from what was drawn", psnr)
	}

	keys, kept := burst(t, true, openh264.EncoderOptions{KeepDebt: true})
	t.Logf("with KeepDebt: %d key frames, %.1f dB", keys, kept)
	if keys != 1 {
		t.Errorf("%d key frames with KeepDebt, want the first alone", keys)
	}

	// A stream without a burst has no key frame forced.
	keys, psnr = burst(t, false, openh264.EncoderOptions{})
	t.Logf("without a burst: %d key frames, %.1f dB", keys, psnr)
	if keys != 1 {
		t.Errorf("%d key frames without a burst, want the first alone", keys)
	}
}
