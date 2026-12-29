//go:build linux

package wlcapture_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/internal/wltest"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
	"github.com/ggstaxx/ggvd/wlcapture"
)

// A screen that plays is captured, encoded and decoded: the whole of
// what a call sends and shows. Each decoded picture is one the screen
// drew, they come in order, and they are close to what was drawn.
func TestCaptureEncodeDecode(t *testing.T) {
	encoders := []struct {
		name string
		// floor is the least the pictures are like what was drawn, in
		// dB. This loop is too slow for every picture with OpenH264
		// at this size, so some are left out, and OpenH264 codes
		// text that scrolls by uneven steps poorly (docs/design.md).
		floor float64
		// gpu has the frames captured into GPU memory, and given to
		// the encoder without their pixels in CPU memory: it can only
		// take them as they are.
		gpu bool
		// unread is how many pictures may be too poor to tell which
		// they are, or more than 4 dB under the floor. On a machine
		// that is busy with other tests OpenH264 is given fewer
		// pictures, further apart, and codes one in a hundred that
		// badly.
		unread int
		make   func(ggvd.EncoderConfig) (ggvd.Encoder, error)
	}{
		{"vaapi", 32, false, 0, func(cfg ggvd.EncoderConfig) (ggvd.Encoder, error) {
			return vaapi.NewEncoder(cfg, vaapi.EncoderOptions{Profile: vaapi.High})
		}},
		{"vaapi from GPU memory", 32, true, 0, func(cfg ggvd.EncoderConfig) (ggvd.Encoder, error) {
			return vaapi.NewEncoder(cfg, vaapi.EncoderOptions{Profile: vaapi.High})
		}},
		{"openh264", 18, false, 3, func(cfg ggvd.EncoderConfig) (ggvd.Encoder, error) {
			return openh264.NewEncoder(cfg, openh264.EncoderOptions{})
		}},
	}
	for _, c := range encoders {
		t.Run(c.name, func(t *testing.T) {
			output := testOutput(t)
			screen, err := wltest.Show(output)
			if err != nil {
				t.Fatal(err)
			}
			defer screen.Close()
			src, err := wlcapture.Open(wlcapture.Options{Output: output, DMABuf: c.gpu})
			if errors.Is(err, ggvd.ErrUnavailable) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			enc, err := c.make(ggvd.EncoderConfig{Width: screen.Width, Height: screen.Height, FrameRate: 30, Bitrate: 6_000_000})
			if errors.Is(err, ggvd.ErrUnavailable) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer enc.Close()
			dec, err := openh264.NewDecoder(openh264.DecoderOptions{})
			if errors.Is(err, ggvd.ErrUnavailable) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer dec.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			screen.Animate(30)
			// The compositor brings a new surface in over most of a
			// second: what is captured meanwhile is not the picture.
			settle := time.Now().Add(1500 * time.Millisecond)
			want := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
			back := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
			last, checked, distinct, unread := -1, 0, 0, 0
			worst, sum := 100.0, 0.0
			var took time.Duration
			for checked < 60 {
				f, err := src.ReadFrame(ctx)
				if err != nil {
					t.Fatalf("after %d frames: %v", checked, err)
				}
				if c.gpu && f.DMABuf == nil {
					f.Release()
					t.Skip("the frames are not in GPU memory")
				}
				in := f
				if c.gpu {
					in = &ggvd.Frame{Format: f.Format, Width: f.Width, Height: f.Height, PTS: f.PTS, DMABuf: f.DMABuf}
				}
				start := time.Now()
				pkt, err := enc.Encode(in)
				f.Release()
				if err != nil {
					t.Fatal(err)
				}
				out, err := dec.Decode(pkt)
				if err != nil {
					t.Fatal(err)
				}
				if out == nil {
					// OpenH264 2.4 gives each picture a packet late.
					continue
				}
				took += time.Since(start)
				err = ggvd.Convert(back, out)
				out.Release()
				if err != nil {
					t.Fatal(err)
				}
				if time.Now().Before(settle) {
					continue
				}
				n := ggvdtest.Number(back)
				if n < last || n > last+30 && last >= 0 {
					if unread++; unread > c.unread {
						t.Fatalf("picture %d after picture %d", n, last)
					}
					continue
				}
				if n != last {
					distinct++
				}
				last = n
				ggvdtest.Draw(want, n)
				psnr := ggvdtest.PSNR(want, back)
				worst, sum = min(worst, psnr), sum+psnr
				if psnr < c.floor-4 {
					unread++
				}
				checked++
			}
			t.Logf("%dx%d: %d pictures, %d of them new, %.1f dB from what was drawn and the worst %.1f dB; %v to encode and decode one", screen.Width, screen.Height, checked, distinct, sum/float64(checked), worst, (took / time.Duration(checked)).Round(100*time.Microsecond))
			if mean := sum / float64(checked); mean < c.floor || unread > c.unread {
				t.Errorf("the pictures are %.1f dB from what was drawn, the worst %.1f dB, and %d are poor or cannot be told", mean, worst, unread)
			}
			if distinct < 20 {
				t.Errorf("%d new pictures in %d frames", distinct, checked)
			}
		})
	}
}
