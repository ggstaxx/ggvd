package videotoolbox_test

import (
	"errors"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/videotoolbox"
)

const width, height = 1280, 720

func encoder(t testing.TB, cfg ggvd.EncoderConfig, o videotoolbox.EncoderOptions) *videotoolbox.Encoder {
	t.Helper()
	enc, err := videotoolbox.NewEncoder(cfg, o)
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no such encoder of VideoToolbox: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { enc.Close() })
	return enc
}

func decoder(t testing.TB, o videotoolbox.DecoderOptions) *videotoolbox.Decoder {
	t.Helper()
	dec, err := videotoolbox.NewDecoder(o)
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no VideoToolbox: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dec.Close() })
	return dec
}

// stream is what an encoder made of the pictures 0 to n-1 of ggvdtest,
// with a key frame where key says.
func stream(t testing.TB, enc ggvd.Encoder, n int, key func(i int) bool) [][]byte {
	t.Helper()
	in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	var out [][]byte
	for i := range n {
		ggvdtest.Draw(in, i)
		in.PTS = time.Duration(i) * time.Second / 30
		if key != nil && key(i) {
			enc.ForceKeyFrame()
		}
		pkt, err := enc.Encode(in)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if len(pkt.Data) == 0 {
			t.Fatalf("frame %d was left out", i)
		}
		out = append(out, slices.Clone(pkt.Data))
	}
	return out
}

// TestEncodeDecode holds each kind of encoder to what a call needs: a
// packet for each frame when Encode returns, a picture for each packet
// when Decode returns, and pictures that are what was drawn. It says
// how long a frame takes.
func TestEncodeDecode(t *testing.T) {
	for _, c := range []struct {
		name string
		o    videotoolbox.EncoderOptions
		d    videotoolbox.DecoderOptions
	}{
		{"as the Mac has it", videotoolbox.EncoderOptions{}, videotoolbox.DecoderOptions{}},
		{"hardware", videotoolbox.EncoderOptions{RequireHardware: true}, videotoolbox.DecoderOptions{RequireHardware: true}},
		{"processor", videotoolbox.EncoderOptions{Software: true}, videotoolbox.DecoderOptions{Software: true}},
		{"low latency", videotoolbox.EncoderOptions{LowLatency: true}, videotoolbox.DecoderOptions{}},
		{"constrained baseline", videotoolbox.EncoderOptions{Profile: videotoolbox.ConstrainedBaseline}, videotoolbox.DecoderOptions{}},
		{"main", videotoolbox.EncoderOptions{Profile: videotoolbox.Main}, videotoolbox.DecoderOptions{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height, FrameRate: 30, Bitrate: 4_000_000}, c.o)
			dec := decoder(t, c.d)
			in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
			back := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
			const frames = 60
			var encode, decode []time.Duration
			bytes, keys := 0, 0
			sum, worst := 0.0, 1000.0
			for i := range frames {
				ggvdtest.Draw(in, i)
				in.PTS = time.Duration(i) * time.Second / 30
				start := time.Now()
				pkt, err := enc.Encode(in)
				encode = append(encode, time.Since(start))
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if len(pkt.Data) == 0 {
					t.Fatalf("frame %d: no packet when Encode returned", i)
				}
				if pkt.PTS != in.PTS {
					t.Errorf("frame %d: the packet is at %v, the frame at %v", i, pkt.PTS, in.PTS)
				}
				if pkt.Key != h264.IsKey(pkt.Data) || pkt.Key != (i == 0) {
					t.Errorf("frame %d: key %v, and its units say %v", i, pkt.Key, h264.IsKey(pkt.Data))
				}
				if pkt.Key {
					keys++
					if sps, pps := h264.ParameterSets(pkt.Data); sps == nil || pps == nil {
						t.Errorf("frame %d: a key frame without its parameter sets", i)
					} else if i == 0 {
						t.Logf("profile %d, level %d", sps[1], sps[3])
					}
				}
				bytes += len(pkt.Data)
				start = time.Now()
				f, err := dec.Decode(pkt)
				decode = append(decode, time.Since(start))
				if errors.Is(err, ggvd.ErrUnsupported) && i == 0 {
					t.Skipf("no such decoder of VideoToolbox: %v", err)
				}
				if err != nil {
					t.Fatalf("packet %d: %v", i, err)
				}
				if f == nil {
					t.Fatalf("packet %d: no picture when Decode returned", i)
				}
				if f.Width != width || f.Height != height || f.Format != ggvd.FormatNV12 || f.CVPixelBuffer == 0 || f.PTS != pkt.PTS {
					t.Fatalf("packet %d: a picture of %v %dx%d at %v, buffer %#x", i, f.Format, f.Width, f.Height, f.PTS, f.CVPixelBuffer)
				}
				if err := ggvd.Convert(back, f); err != nil {
					t.Fatal(err)
				}
				f.Release()
				if n := ggvdtest.Number(back); n != i {
					t.Fatalf("packet %d holds picture %d", i, n)
				}
				db := ggvdtest.PSNR(in, back)
				sum, worst = sum+db, min(worst, db)
			}
			slices.Sort(encode)
			slices.Sort(decode)
			t.Logf("encoder %q, hardware %v; decoder hardware %v", enc.Name(), enc.Hardware(), dec.Hardware())
			t.Logf("%d frames of %dx%d: %d kbit/s, %.1f dB from what was drawn and the worst %.1f dB", frames, width, height, bytes*8*30/frames/1000, sum/frames, worst)
			t.Logf("a frame takes %v to encode (the longest %v) and %v to decode (the longest %v), each done when the call returns",
				encode[frames/2].Round(100*time.Microsecond), encode[frames-1].Round(100*time.Microsecond),
				decode[frames/2].Round(100*time.Microsecond), decode[frames-1].Round(100*time.Microsecond))
			if sum/frames < 30 || worst < 24 {
				t.Errorf("the pictures are %.1f dB from what was drawn, and the worst %.1f dB", sum/frames, worst)
			}
			if c.o.RequireHardware && !enc.Hardware() {
				t.Error("an encoder that was to be hardware says it is not")
			}
			if c.o.Software && enc.Hardware() {
				t.Error("an encoder that was to be on the processor says it is hardware")
			}
		})
	}
}

func TestForceKeyFrame(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height}, videotoolbox.EncoderOptions{})
	in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	for i := range 40 {
		ggvdtest.Draw(in, i)
		in.PTS = time.Duration(i) * time.Second / 30
		if i == 10 || i == 25 {
			enc.ForceKeyFrame()
		}
		pkt, err := enc.Encode(in)
		if err != nil {
			t.Fatal(err)
		}
		want := i == 0 || i == 10 || i == 25
		if pkt.Key != want || h264.IsKey(pkt.Data) != want {
			t.Errorf("frame %d: key %v, want %v", i, pkt.Key, want)
		}
		if sps, pps := h264.ParameterSets(pkt.Data); want && (sps == nil || pps == nil) {
			t.Errorf("frame %d: a key frame without its parameter sets", i)
		}
	}
}

// grain adds to each pixel a little noise of its own, which costs an
// encoder much when it codes finely and nothing when it codes coarsely:
// a picture whose bitrate follows what the encoder is asked for.
func grain(f *ggvd.Frame, r *rand.Rand) {
	p := f.Planes[0]
	for y := range f.Height {
		row := p.Data[y*p.Stride:][:f.Width*4]
		for x := 0; x < len(row); x += 4 {
			v := r.Uint32()
			for c := range 3 {
				row[x+c] = byte(min(max(int(row[x+c])+int(v>>(8*c)&15)-8, 0), 255))
			}
		}
	}
}

// TestSetBitrate codes the test picture with grain at a bitrate and then
// at lower ones, and holds that what comes out follows.
func TestSetBitrate(t *testing.T) {
	if raceDetector {
		t.Skip("the pictures take minutes to draw with the race detector")
	}
	const seconds = 4
	targets := []int{4_000_000, 1_500_000, 600_000}
	for _, v := range []struct {
		name string
		o    videotoolbox.EncoderOptions
	}{
		{"as the Mac has it", videotoolbox.EncoderOptions{}},
		{"limit", videotoolbox.EncoderOptions{Limit: true}},
		{"low latency", videotoolbox.EncoderOptions{LowLatency: true}},
		{"processor", videotoolbox.EncoderOptions{Software: true}},
	} {
		t.Run(v.name, func(t *testing.T) {
			in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
			r := rand.New(rand.NewPCG(1, 2))
			n := 0
			// run codes some seconds and returns the kbit/s of each,
			// and the frames left out.
			run := func(enc *videotoolbox.Encoder) (rates []int, out int) {
				for range seconds {
					bytes := 0
					for range 30 {
						ggvdtest.Draw(in, n)
						grain(in, r)
						in.PTS = time.Duration(n) * time.Second / 30
						n++
						pkt, err := enc.Encode(in)
						if err != nil {
							t.Fatal(err)
						}
						bytes += len(pkt.Data)
						if len(pkt.Data) == 0 {
							out++
						}
					}
					rates = append(rates, bytes*8/1000)
				}
				return rates, out
			}
			enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height, FrameRate: 30, Bitrate: targets[0]}, v.o)
			var last []int
			for i, target := range targets {
				if i > 0 {
					if err := enc.SetBitrate(target); err != nil {
						t.Fatal(err)
					}
				}
				rates, out := run(enc)
				t.Logf("encoder %q asked for %d kbit/s: %v kbit/s in each second, %d frames left out", enc.Name(), target/1000, rates, out)
				// The second half, when the encoder has had the time
				// to follow.
				got := (rates[seconds-1] + rates[seconds-2]) / 2
				last = append(last, got)
				if got < target/1000*4/10 || got > target/1000*2 {
					t.Errorf("%d kbit/s when asked for %d", got, target/1000)
				}
			}
			if last[2] >= last[0]*6/10 {
				t.Errorf("%d kbit/s when asked for %d, after %d when asked for %d", last[2], targets[2]/1000, last[0], targets[0]/1000)
			}
			// An encoder that starts at the lowest, to tell a change
			// that is not followed from a bitrate that is not.
			fresh := encoder(t, ggvd.EncoderConfig{Width: width, Height: height, FrameRate: 30, Bitrate: targets[2]}, v.o)
			rates, out := run(fresh)
			t.Logf("encoder %q made for %d kbit/s: %v kbit/s in each second, %d frames left out", fresh.Name(), targets[2]/1000, rates, out)
			if enc.SetBitrate(0) == nil {
				t.Error("a bitrate of nothing was taken")
			}
		})
	}
}

func TestDecodeAfterLoss(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height}, videotoolbox.EncoderOptions{})
	dec := decoder(t, videotoolbox.DecoderOptions{})
	in := stream(t, enc, 20, func(i int) bool { return i == 12 })
	back := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	for i, data := range in {
		if i == 5 {
			continue
		}
		f, err := dec.Decode(ggvd.Packet{Data: data})
		switch {
		case i > 5 && i < 12:
			if !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
				t.Errorf("packet %d after a lost one: %v", i, err)
			}
			f.Release()
		case err != nil:
			t.Fatalf("packet %d: %v", i, err)
		default:
			if err := ggvd.Convert(back, f); err != nil {
				t.Fatal(err)
			}
			f.Release()
			if n := ggvdtest.Number(back); n != i {
				t.Errorf("packet %d holds picture %d", i, n)
			}
		}
	}
}

func TestDecodeStartsAtAKeyFrame(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height}, videotoolbox.EncoderOptions{})
	dec := decoder(t, videotoolbox.DecoderOptions{})
	in := stream(t, enc, 12, func(i int) bool { return i == 8 })
	for i, data := range in[3:] {
		f, err := dec.Decode(ggvd.Packet{Data: data})
		if i+3 < 8 {
			if !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
				t.Errorf("packet %d before a key frame: %v", i+3, err)
			}
		} else if err != nil || f == nil {
			t.Errorf("packet %d: %v", i+3, err)
		}
		f.Release()
	}
}

// TestDecodeDamaged gives the decoder streams with bytes changed, cut
// short and out of order. It may refuse any of them: it must not crash,
// and what it refuses it refuses as the interface says.
func TestDecodeDamaged(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: 320, Height: 180}, videotoolbox.EncoderOptions{})
	src := ggvd.NewFrame(ggvd.FormatBGRX, 320, 180)
	var in [][]byte
	for i := range 8 {
		ggvdtest.Draw(src, i)
		src.PTS = time.Duration(i) * time.Second / 30
		pkt, err := enc.Encode(src)
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, slices.Clone(pkt.Data))
	}
	r := rand.New(rand.NewPCG(3, 4))
	pictures, refused := 0, 0
	for variant := range 300 {
		dec, err := videotoolbox.NewDecoder(videotoolbox.DecoderOptions{})
		if err != nil {
			t.Skip(err)
		}
		for i, data := range in {
			data = slices.Clone(data)
			switch variant % 4 {
			case 0:
				for range 1 + r.IntN(4) {
					data[r.IntN(len(data))] ^= byte(1 << r.IntN(8))
				}
			case 1:
				data = data[:r.IntN(len(data))]
			case 2:
				at := r.IntN(len(data))
				for j := at; j < min(at+16, len(data)); j++ {
					data[j] = byte(r.Uint32())
				}
			case 3:
				if i > 0 {
					data = append(data, in[r.IntN(len(in))]...)
				}
			}
			f, err := dec.Decode(ggvd.Packet{Data: data})
			if err != nil {
				refused++
				if !errors.Is(err, ggvd.ErrKeyFrameNeeded) && !errors.Is(err, ggvd.ErrUnsupported) {
					t.Errorf("variant %d, packet %d: %v", variant, i, err)
				}
			}
			if f != nil {
				pictures++
				if err := f.Check(); err != nil {
					t.Errorf("variant %d, packet %d: %v", variant, i, err)
				}
				f.Release()
			}
		}
		dec.Close()
	}
	t.Logf("%d pictures and %d refusals of 2400 damaged packets", pictures, refused)
}

// packets cuts a stream into its pictures, each with the units that
// come before its slices.
func packets(data []byte) [][]byte {
	var out [][]byte
	var cur []byte
	has := false
	for unit := range h264.Units(data) {
		k := h264.Type(unit)
		slice := k == h264.Slice || k == h264.IDR
		if has && (!slice || (len(unit) > 1 && unit[1]&0x80 != 0)) {
			out, cur, has = append(out, cur), nil, false
		}
		cur = append(append(cur, 0, 0, 0, 1), unit...)
		has = has || slice
	}
	if has {
		out = append(out, cur)
	}
	return out
}

// TestDecodeStreamsOfX264 decodes streams of another encoder, with
// what this one does not make: CABAC and 8x8 transforms, several
// slices in a picture, sizes that are no multiple of 16.
func TestDecodeStreamsOfX264(t *testing.T) {
	for _, name := range []string{"baseline", "high", "slices"} {
		t.Run(name, func(t *testing.T) {
			dec := decoder(t, videotoolbox.DecoderOptions{})
			data, err := os.ReadFile("../internal/avc/testdata/" + name + ".264")
			if err != nil {
				t.Fatal(err)
			}
			pictures := 0
			for i, p := range packets(data) {
				f, err := dec.Decode(ggvd.Packet{Data: p})
				if err != nil {
					t.Fatalf("packet %d: %v", i, err)
				}
				if f == nil {
					continue
				}
				if f.Width != 130 || f.Height != 98 {
					t.Fatalf("a picture of %dx%d, want 130x98", f.Width, f.Height)
				}
				pictures++
				f.Release()
			}
			if pictures != 16 {
				t.Errorf("%d pictures, want 16", pictures)
			}
		})
	}
	t.Run("pictures out of order", func(t *testing.T) {
		dec := decoder(t, videotoolbox.DecoderOptions{})
		data, err := os.ReadFile("../internal/avc/testdata/bframes.264")
		if err != nil {
			t.Fatal(err)
		}
		unsupported := false
		for _, p := range packets(data) {
			f, err := dec.Decode(ggvd.Packet{Data: p})
			unsupported = unsupported || errors.Is(err, ggvd.ErrUnsupported)
			f.Release()
		}
		if !unsupported {
			t.Error("a stream with B frames was not refused as unsupported")
		}
	})
}

func TestDecodeRefusesLargePictures(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height}, videotoolbox.EncoderOptions{})
	dec := decoder(t, videotoolbox.DecoderOptions{MaxWidth: 640, MaxHeight: 480})
	in := stream(t, enc, 1, nil)
	if f, err := dec.Decode(ggvd.Packet{Data: in[0]}); !errors.Is(err, ggvd.ErrUnsupported) {
		f.Release()
		t.Errorf("a picture of %dx%d for a decoder of 640x480 at most: %v", width, height, err)
	}
}

// TestEncodeFromBuffer gives the encoder the buffers of the system that
// the decoder made, without their pixels in CPU memory: it can only
// take them as they are.
func TestEncodeFromBuffer(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height, Bitrate: 6_000_000}, videotoolbox.EncoderOptions{})
	again := encoder(t, ggvd.EncoderConfig{Width: width, Height: height, Bitrate: 6_000_000}, videotoolbox.EncoderOptions{})
	dec := decoder(t, videotoolbox.DecoderOptions{})
	dec2 := decoder(t, videotoolbox.DecoderOptions{})
	in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	back := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	sum := 0.0
	const frames = 20
	for i := range frames {
		ggvdtest.Draw(in, i)
		in.PTS = time.Duration(i) * time.Second / 30
		pkt, err := enc.Encode(in)
		if err != nil {
			t.Fatal(err)
		}
		f, err := dec.Decode(pkt)
		if err != nil {
			t.Fatal(err)
		}
		pkt, err = again.Encode(&ggvd.Frame{Format: f.Format, Width: f.Width, Height: f.Height, PTS: f.PTS, CVPixelBuffer: f.CVPixelBuffer})
		f.Release()
		if err != nil {
			t.Fatalf("frame %d from its buffer: %v", i, err)
		}
		f, err = dec2.Decode(pkt)
		if err != nil {
			t.Fatal(err)
		}
		if err := ggvd.Convert(back, f); err != nil {
			t.Fatal(err)
		}
		f.Release()
		if n := ggvdtest.Number(back); n != i {
			t.Fatalf("frame %d came back as picture %d", i, n)
		}
		sum += ggvdtest.PSNR(in, back)
	}
	t.Logf("coded twice, the second time from the buffer: %.1f dB from what was drawn", sum/frames)
	if sum/frames < 28 {
		t.Errorf("the pictures coded from buffers are %.1f dB from what was drawn", sum/frames)
	}
}

func TestAfterClose(t *testing.T) {
	enc := encoder(t, ggvd.EncoderConfig{Width: width, Height: height}, videotoolbox.EncoderOptions{})
	dec := decoder(t, videotoolbox.DecoderOptions{})
	in := ggvd.NewFrame(ggvd.FormatBGRX, width, height)
	pkt, err := enc.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	data := slices.Clone(pkt.Data)
	f, err := dec.Decode(ggvd.Packet{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	enc.Close()
	dec.Close()
	// A frame outlives its decoder.
	if err := f.Check(); err != nil {
		t.Error(err)
	}
	_ = f.Planes[0].Data[len(f.Planes[0].Data)-1]
	f.Release()
	if _, err := enc.Encode(in); !errors.Is(err, ggvd.ErrClosed) {
		t.Errorf("Encode after Close: %v", err)
	}
	if _, err := dec.Decode(ggvd.Packet{Data: data}); !errors.Is(err, ggvd.ErrClosed) {
		t.Errorf("Decode after Close: %v", err)
	}
	if enc.Close() != nil || dec.Close() != nil {
		t.Error("a second Close failed")
	}
	if _, err := videotoolbox.NewEncoder(ggvd.EncoderConfig{Width: 641, Height: 360}, videotoolbox.EncoderOptions{}); err == nil {
		t.Error("an encoder of an odd width was made")
	}
}
