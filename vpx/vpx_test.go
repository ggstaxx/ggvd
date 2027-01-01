package vpx_test

import (
	"errors"
	"os"
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/demux"
	"github.com/ggstaxx/ggvd/vpx"
)

func decoder(t *testing.T, codec ggvd.Codec) *vpx.Decoder {
	t.Helper()
	d, err := vpx.NewDecoder(codec, vpx.DecoderOptions{})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func file(t *testing.T, name string) (demux.Reader, ggvd.Codec) {
	t.Helper()
	f, err := os.Open("../demux/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	in, err := demux.Open(f, info.Size())
	if err != nil {
		t.Fatal(err)
	}
	track, _ := in.First(demux.Video)
	codec, _ := track.VideoCodec()
	return in.Reader(track.ID), codec
}

func TestOtherCodec(t *testing.T) {
	if _, err := vpx.NewDecoder(ggvd.H264, vpx.DecoderOptions{}); !errors.Is(err, ggvd.ErrUnavailable) {
		t.Errorf("a decoder for H.264: %v", err)
	}
}

// TestDamage damages a packet, after which the decoder asks for a key
// frame, and goes on from the next.
func TestDamage(t *testing.T) {
	for _, name := range []string{"vp8.webm", "vp9.webm"} {
		t.Run(name, func(t *testing.T) {
			r, codec := file(t, name)
			d := decoder(t, codec)
			asked, after := 0, 0
			for i := 0; ; i++ {
				p, err := r.Next()
				if err != nil {
					break
				}
				if i == 0 {
					// Nothing is decoded before a key frame.
					late := p
					late.Key = false
					if _, err := d.Decode(late); !errors.Is(err, ggvd.ErrKeyFrameNeeded) {
						t.Errorf("a packet that is no key frame, first: %v", err)
					}
				}
				if i == 3 {
					p.Data = p.Data[:1]
					p.Data[0] = 0xff
				}
				f, err := d.Decode(p)
				switch {
				case errors.Is(err, ggvd.ErrKeyFrameNeeded):
					asked++
					if p.Key {
						t.Errorf("packet %d: a key frame is refused: %v", i, err)
					}
				case err != nil:
					t.Fatal(err)
				case f != nil:
					if asked > 0 {
						after++
					}
					f.Release()
				}
			}
			if asked == 0 || after == 0 {
				t.Errorf("%d requests for a key frame, and %d pictures after them", asked, after)
			}
		})
	}
}

func TestClosed(t *testing.T) {
	d := decoder(t, ggvd.VP9)
	d.Close()
	if _, err := d.Decode(ggvd.Packet{Data: []byte{1}, Key: true}); !errors.Is(err, ggvd.ErrClosed) {
		t.Error(err)
	}
}
