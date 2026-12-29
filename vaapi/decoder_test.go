package vaapi_test

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/vaapi"
)

// hardware makes a VA-API decoder, or skips the test on a machine
// without one.
func hardware(t testing.TB) *vaapi.Decoder {
	t.Helper()
	dec, err := vaapi.NewDecoder(vaapi.DecoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no VA-API decoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dec.Close() })
	return dec
}

// packets cuts a stream into its pictures, each with the units that
// come before its slices.
func packets(data []byte) [][]byte {
	var out [][]byte
	var cur []byte
	slices := false
	for unit := range h264.Units(data) {
		k := h264.Type(unit)
		slice := k == h264.Slice || k == h264.IDR
		// A slice that begins at the first macroblock begins a picture.
		if slices && (!slice || (len(unit) > 1 && unit[1]&0x80 != 0)) {
			out, cur, slices = append(out, cur), nil, false
		}
		cur = append(append(cur, 0, 0, 0, 1), unit...)
		slices = slices || slice
	}
	if slices {
		out = append(out, cur)
	}
	return out
}

func clip(t testing.TB, name string) [][]byte {
	t.Helper()
	data, err := os.ReadFile("../internal/avc/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return packets(data)
}

// picture is the luma and the two chroma planes of a frame, without the
// padding of its rows.
func picture(t testing.TB, f *ggvd.Frame) [3][]byte {
	t.Helper()
	w, h := f.Width, f.Height
	cw, ch := (w+1)/2, (h+1)/2
	var out [3][]byte
	for y := range h {
		out[0] = append(out[0], f.Planes[0].Data[y*f.Planes[0].Stride:][:w]...)
	}
	switch f.Format {
	case ggvd.FormatNV12:
		p := f.Planes[1]
		for y := range ch {
			row := p.Data[y*p.Stride:][:2*cw]
			for x := range cw {
				out[1], out[2] = append(out[1], row[2*x]), append(out[2], row[2*x+1])
			}
		}
	case ggvd.FormatI420:
		for i := 1; i <= 2; i++ {
			p := f.Planes[i]
			for y := range ch {
				out[i] = append(out[i], p.Data[y*p.Stride:][:cw]...)
			}
		}
	default:
		t.Fatalf("a frame of format %v", f.Format)
	}
	return out
}

// decodeAll gives the pictures a decoder makes of packets.
func decodeAll(t testing.TB, dec ggvd.Decoder, in [][]byte) [][3][]byte {
	t.Helper()
	var out [][3][]byte
	for i, data := range in {
		f, err := dec.Decode(ggvd.Packet{Data: data, PTS: time.Duration(i)})
		if err != nil {
			t.Fatalf("packet %d: %v", i, err)
		}
		if f == nil {
			continue
		}
		out = append(out, picture(t, f))
		f.Release()
	}
	return out
}

// Decoding is exact: the pictures are those of another decoder, to the
// sample.
func TestDecodeAsOpenH264(t *testing.T) {
	for _, name := range []string{"baseline.264", "high.264", "slices.264"} {
		t.Run(name, func(t *testing.T) {
			in := clip(t, name)
			if len(in) != 16 {
				t.Fatalf("%d pictures in the stream, want 16", len(in))
			}
			got := decodeAll(t, hardware(t), in)
			if len(got) != 16 {
				t.Fatalf("%d pictures decoded, want 16", len(got))
			}
			if n := len(got[0][0]); n != 130*98 {
				t.Fatalf("a picture of %d samples, want 130x98", n)
			}
			// The other decoder may be a picture late.
			want := decodeAll(t, decoder(t), in)
			if len(want) < 15 {
				t.Fatalf("the reference decoded %d pictures", len(want))
			}
			for i := range want {
				for p := range 3 {
					if !bytes.Equal(got[i][p], want[i][p]) {
						diff := 0
						for j := range got[i][p] {
							if got[i][p][j] != want[i][p][j] {
								diff++
							}
						}
						t.Errorf("picture %d, plane %d: %d of %d samples differ", i, p, diff, len(got[i][p]))
					}
				}
			}
		})
	}
}

// What the encoder of this package writes, its own decoder reads.
func TestDecodeOwnEncoding(t *testing.T) {
	// The second size is not whole macroblocks, and is cropped.
	for _, size := range [][2]int{{640, 368}, {642, 362}} {
		w, h := size[0], size[1]
		enc := encoder(t, ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 2_000_000}, vaapi.EncoderOptions{Profile: vaapi.High})
		dec := hardware(t)
		src, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
		for n := range 40 {
			ggvdtest.Draw(src, n)
			pkt, err := enc.Encode(src)
			if err != nil {
				t.Fatal(err)
			}
			pkt.PTS = time.Duration(1000 + n)
			f, err := dec.Decode(pkt)
			if err != nil || f == nil {
				t.Fatalf("frame %d: %v, %v", n, f, err)
			}
			if f.Width != w || f.Height != h || f.Format != ggvd.FormatNV12 || f.PTS != pkt.PTS {
				t.Fatalf("frame %d is %v %dx%d at %d", n, f.Format, f.Width, f.Height, f.PTS)
			}
			if err := ggvd.Convert(back, f); err != nil {
				t.Fatal(err)
			}
			f.Release()
			if got := ggvdtest.Number(back); got != n {
				t.Errorf("frame %d: decoded picture %d", n, got)
			}
			if db := ggvdtest.PSNR(src, back); db < 30 {
				t.Errorf("frame %d of %dx%d: %.1f dB", n, w, h, db)
			}
		}
	}
}

func TestDecodeAfterLoss(t *testing.T) {
	// A key frame every 8 pictures.
	in := clip(t, "baseline.264")
	dec := hardware(t)
	whole := decodeAll(t, hardware(t), in)
	for i, data := range in {
		if i == 3 {
			continue
		}
		f, err := dec.Decode(ggvd.Packet{Data: data})
		switch {
		case i < 3 || i >= 8:
			if err != nil || f == nil {
				t.Fatalf("packet %d: %v, %v", i, f, err)
			}
			if got := picture(t, f); !bytes.Equal(got[0], whole[i][0]) {
				t.Errorf("picture %d is not what it is without the loss", i)
			}
			f.Release()
		default:
			if !errors.Is(err, ggvd.ErrKeyFrameNeeded) || f != nil {
				t.Fatalf("packet %d after a loss: %v, %v", i, f, err)
			}
		}
	}
}

func TestDecodeStartsAtAKeyFrame(t *testing.T) {
	in := clip(t, "baseline.264")
	dec := hardware(t)
	for i, data := range in[5:] {
		f, err := dec.Decode(ggvd.Packet{Data: data})
		if i < 3 {
			if !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
				t.Fatalf("packet %d before a key frame: %v, %v", i, f, err)
			}
			continue
		}
		if err != nil || f == nil {
			t.Fatalf("packet %d: %v, %v", i, f, err)
		}
		f.Release()
	}
}

func TestDecodeRefusesBFrames(t *testing.T) {
	dec := hardware(t)
	var refused error
	for _, data := range clip(t, "bframes.264") {
		f, err := dec.Decode(ggvd.Packet{Data: data})
		if f != nil {
			f.Release()
		}
		if err != nil {
			refused = err
			break
		}
	}
	if !errors.Is(refused, ggvd.ErrUnsupported) {
		t.Fatalf("a stream with B frames: %v", refused)
	}
}

// A damaged stream is an error or a wrong picture, and nothing worse.
func TestDecodeDamaged(t *testing.T) {
	in := clip(t, "high.264")
	dec := hardware(t)
	for round := range 400 {
		// One packet of the stream is damaged, and those after it are
		// sent as they are.
		which := round % len(in)
		for i, data := range in {
			if i == which {
				data = bytes.Clone(data)
				// Past the start code and the type of the first unit.
				at := 5 + (round*31)%(len(data)-5)
				data[at] ^= byte(1 << (round % 8))
				if round%5 == 4 {
					data = data[:at]
				}
			}
			if f, _ := dec.Decode(ggvd.Packet{Data: data}); f != nil {
				f.Release()
			}
		}
	}
	// And decodes a good stream after it.
	if got := decodeAll(t, dec, in); len(got) != 16 {
		t.Fatalf("%d pictures after the damage", len(got))
	}
}

func TestDecodeAfterClose(t *testing.T) {
	dec := hardware(t)
	if err := dec.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := dec.Decode(ggvd.Packet{Data: clip(t, "baseline.264")[0]}); !errors.Is(err, ggvd.ErrClosed) {
		t.Fatalf("decoding after Close: %v", err)
	}
	if err := dec.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRefusesLargePictures(t *testing.T) {
	dec, err := vaapi.NewDecoder(vaapi.DecoderOptions{MaxWidth: 128})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no VA-API decoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	if _, err := dec.Decode(ggvd.Packet{Data: clip(t, "baseline.264")[0]}); !errors.Is(err, ggvd.ErrUnsupported) {
		t.Fatalf("a picture of 130 across with 128 allowed: %v", err)
	}
}

func TestDecodeWithoutFirstSlice(t *testing.T) {
	in := clip(t, "slices.264")
	dec := hardware(t)
	for i, data := range in[:3] {
		if i == 2 {
			// The picture without its first slice.
			n := 0
			for unit := range h264.Units(data) {
				if n++; n > 1 {
					data = append([]byte{0, 0, 0, 1}, unit...)
					break
				}
			}
		}
		f, err := dec.Decode(ggvd.Packet{Data: data})
		if i < 2 {
			if err != nil || f == nil {
				t.Fatalf("packet %d: %v, %v", i, f, err)
			}
			f.Release()
		} else if !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
			t.Fatalf("a picture without its first slice: %v, %v", f, err)
		}
	}
}

// gpu makes a decoder whose frames are in GPU memory.
func gpu(t *testing.T) *vaapi.Decoder {
	t.Helper()
	dec, err := vaapi.NewDecoder(vaapi.DecoderOptions{DMABuf: true})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skipf("no VA-API decoder: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dec.Close() })
	return dec
}

// A frame in GPU memory is read by coding it again, which the encoder
// does from that memory, and decoding that.
func TestDecodeToGPUMemory(t *testing.T) {
	for _, size := range [][2]int{{640, 368}, {642, 362}} {
		w, h := size[0], size[1]
		first := encoder(t, ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 4_000_000}, vaapi.EncoderOptions{Profile: vaapi.High})
		second := encoder(t, ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 4_000_000}, vaapi.EncoderOptions{Profile: vaapi.High})
		dec, check := gpu(t), hardware(t)
		src, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
		for n := range 30 {
			ggvdtest.Draw(src, n)
			pkt, err := first.Encode(src)
			if err != nil {
				t.Fatal(err)
			}
			f, err := dec.Decode(pkt)
			if err != nil || f == nil {
				t.Fatalf("frame %d: %v, %v", n, f, err)
			}
			if f.DMABuf == nil || f.InMemory() {
				f.Release()
				t.Skip("the device gives no frames in GPU memory")
			}
			if f.Width != w || f.Height != h || f.Format != ggvd.FormatBGRX || f.DMABuf.FourCC != ggvd.FormatBGRX.FourCC() || len(f.DMABuf.Planes) != 1 {
				t.Fatalf("frame %d is %v %dx%d, %+v", n, f.Format, f.Width, f.Height, f.DMABuf)
			}
			again, err := second.Encode(f)
			f.Release()
			if err != nil {
				t.Fatal(err)
			}
			g, err := check.Decode(again)
			if err != nil || g == nil {
				t.Fatalf("frame %d, coded again: %v, %v", n, g, err)
			}
			if err := ggvd.Convert(back, g); err != nil {
				t.Fatal(err)
			}
			g.Release()
			if got := ggvdtest.Number(back); got != n {
				t.Errorf("frame %d: decoded picture %d", n, got)
			}
			if db := ggvdtest.PSNR(src, back); db < 28 {
				t.Errorf("frame %d of %dx%d: %.1f dB after two codings", n, w, h, db)
			}
		}
	}
}

func TestDecodeLendsSomeFrames(t *testing.T) {
	in := clip(t, "baseline.264")
	dec := gpu(t)
	var lent []*ggvd.Frame
	var full error
	for _, data := range in {
		f, err := dec.Decode(ggvd.Packet{Data: data})
		if err != nil {
			full = err
			break
		}
		if f.DMABuf == nil {
			f.Release()
			t.Skip("the device gives no frames in GPU memory")
		}
		lent = append(lent, f)
	}
	if full == nil || errors.Is(full, ggvd.ErrKeyFrameNeeded) || len(lent) < 4 {
		t.Fatalf("%d frames lent and none released: %v", len(lent), full)
	}
	// Each has memory of its own.
	seen := map[int]bool{}
	for _, f := range lent {
		if fd := f.DMABuf.Planes[0].FD; seen[fd] {
			t.Errorf("two frames in descriptor %d", fd)
		} else {
			seen[fd] = true
		}
	}
	// With one released the stream goes on where it was.
	lent[0].Release()
	f, err := dec.Decode(ggvd.Packet{Data: in[len(lent)+1]})
	if err != nil || f == nil {
		t.Fatalf("after a frame was released: %v, %v", f, err)
	}
	// Frames outlive the decoder.
	dec.Close()
	f.Release()
	for _, f := range lent[1:] {
		f.Release()
	}
}
