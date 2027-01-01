package openh264_test

import (
	"errors"
	"os"
	"testing"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
)

// TestPicturesOutOfOrder decodes a stream with B frames, a packet a
// picture, three times over. A decoder that was not told asks for a key
// frame at the first B slice and loses no picture from the next key
// frame on; one that was told loses none at all.
func TestPicturesOutOfOrder(t *testing.T) {
	library(t)
	data, err := os.ReadFile("../internal/avc/testdata/bframes.264")
	if err != nil {
		t.Fatal(err)
	}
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

	// rounds decodes the stream three times and returns the pictures
	// and the requests for a key frame of each time.
	rounds := func(o openh264.DecoderOptions) (pictures, asked [3]int) {
		dec, err := openh264.NewDecoder(o)
		if err != nil {
			t.Fatal(err)
		}
		defer dec.Close()
		for round := range 3 {
			for i, p := range packets {
				f, err := dec.Decode(ggvd.Packet{Data: p})
				switch {
				case errors.Is(err, ggvd.ErrKeyFrameNeeded):
					asked[round]++
				case err != nil:
					t.Fatalf("round %d, packet %d: %v", round, i, err)
				case f != nil:
					if f.Width != 130 || f.Height != 98 {
						t.Fatalf("a picture of %dx%d", f.Width, f.Height)
					}
					f.Release()
					pictures[round]++
				}
			}
		}
		return pictures, asked
	}
	// The library holds the last pictures of a stream back until the
	// next begins: two at most here.
	n := len(packets)
	pictures, asked := rounds(openh264.DecoderOptions{})
	t.Logf("not told: %v pictures and %v requests for a key frame, of %d packets a round", pictures, asked, n)
	// Version 2.4 is never asked for a picture early, and has nothing
	// to find out.
	if asked[0] == 0 && pictures[0] < n-2 || asked[1] != 0 || asked[2] != 0 {
		t.Errorf("%v requests for a key frame", asked)
	}
	if pictures[1] < n-2 || pictures[2] != n {
		t.Errorf("%v pictures of %d after the first round", pictures, n)
	}
	pictures, asked = rounds(openh264.DecoderOptions{Reorder: true})
	t.Logf("told: %v pictures and %v requests for a key frame", pictures, asked)
	if asked != [3]int{} {
		t.Errorf("%v requests for a key frame from a decoder that was told", asked)
	}
	if pictures[0] < n-2 || pictures[1] != n || pictures[2] != n {
		t.Errorf("%v pictures of %d", pictures, n)
	}
}

// TestFlush gets the pictures that the library still holds after the last
// packet, and decodes the stream again after that.
func TestFlush(t *testing.T) {
	library(t)
	data, err := os.ReadFile("../internal/avc/testdata/bframes.264")
	if err != nil {
		t.Fatal(err)
	}
	dec, err := openh264.NewDecoder(openh264.DecoderOptions{Reorder: true})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	for round := range 2 {
		packets, pictures, late := 0, 0, 0
		count := func(f *ggvd.Frame, err error) bool {
			if err != nil {
				t.Fatal(err)
			}
			if f == nil {
				return false
			}
			f.Release()
			pictures++
			return true
		}
		var cur []byte
		slices := false
		decode := func() {
			packets++
			count(dec.Decode(ggvd.Packet{Data: cur}))
			cur, slices = nil, false
		}
		for unit := range h264.Units(data) {
			k := h264.Type(unit)
			slice := k == h264.Slice || k == h264.IDR
			if slices && (!slice || unit[1]&0x80 != 0) {
				decode()
			}
			cur = append(append(cur, 0, 0, 0, 1), unit...)
			slices = slices || slice
		}
		decode()
		for count(dec.Flush()) {
			late++
		}
		t.Logf("round %d: %d pictures of %d packets, %d of them late", round, pictures, packets, late)
		if pictures != packets {
			t.Errorf("round %d: %d pictures of %d packets", round, pictures, packets)
		}
	}
}
