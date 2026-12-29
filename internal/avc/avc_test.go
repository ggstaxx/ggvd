package avc

import (
	"errors"
	"math/bits"
	"os"
	"testing"

	"github.com/ggstaxx/ggvd/h264"
)

// The streams of testdata are 16 pictures of ffmpeg's testsrc2 at 130x98,
// coded by x264: baseline with a key frame every 8, high with three
// reference pictures, weighted prediction and scaling lists, one with B
// frames, and one of three slices a picture.

// walk reads every unit of a stream as a decoder does, and returns the
// headers of the slices.
func walk(t testing.TB, data []byte) (headers []*SliceHeader, sps *SPS, pps *PPS) {
	var sets Sets
	var refs Refs
	var cur *Picture
	var last *SliceHeader
	finish := func() {
		if cur == nil {
			return
		}
		cur.ID = len(headers)
		if _, err := refs.Finish(last, sps, cur); err != nil {
			t.Fatalf("picture %d: %v", cur.ID, err)
		}
		if n := len(refs.Pictures()); n > max(int(sps.MaxNumRefFrames), 1) {
			t.Fatalf("%d reference pictures of %d", n, sps.MaxNumRefFrames)
		}
		cur = nil
	}
	for unit := range h264.Units(data) {
		switch h264.Type(unit) {
		case h264.SPS:
			s, err := ParseSPS(unit)
			if err != nil {
				t.Fatal(err)
			}
			sets.PutSPS(s)
		case h264.PPS:
			p, err := ParsePPS(unit)
			if err != nil {
				t.Fatal(err)
			}
			sets.PutPPS(p)
		case h264.Slice, h264.IDR:
			h, s, p, err := ParseSliceHeader(unit, &sets)
			if err != nil {
				t.Fatalf("slice %d: %v", len(headers), err)
			}
			if h.FirstMb == 0 {
				finish()
				sps, pps = s, p
				var gap bool
				if cur, gap, err = refs.Start(h, s); err != nil || gap {
					t.Fatalf("slice %d: gap %v, %v", len(headers), gap, err)
				}
			}
			if h.Type == SliceP {
				list, err := refs.List0(h, s)
				if err != nil {
					t.Fatalf("slice %d: %v", len(headers), err)
				}
				for i, ref := range list {
					if ref == nil {
						t.Fatalf("slice %d: no picture at %d of its list", len(headers), i)
					}
				}
			}
			last = h
			headers = append(headers, h)
		}
	}
	finish()
	return headers, sps, pps
}

func stream(t testing.TB, name string) []byte {
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBaseline(t *testing.T) {
	headers, sps, pps := walk(t, stream(t, "baseline.264"))
	if sps.ProfileIDC != 66 || sps.Width() != 130 || sps.Height() != 98 || sps.WidthMbs != 9 || sps.HeightMbs != 7 {
		t.Errorf("profile %d, %dx%d in %dx%d macroblocks", sps.ProfileIDC, sps.Width(), sps.Height(), sps.WidthMbs, sps.HeightMbs)
	}
	if sps.POCType != 2 || sps.MaxNumRefFrames != 1 || sps.HasScaling {
		t.Errorf("order type %d, %d reference frames, scaling %v", sps.POCType, sps.MaxNumRefFrames, sps.HasScaling)
	}
	if pps.CABAC || pps.Transform8x8Mode {
		t.Errorf("CABAC %v, 8x8 transform %v in a baseline stream", pps.CABAC, pps.Transform8x8Mode)
	}
	if len(headers) != 16 {
		t.Fatalf("%d slices, want 16", len(headers))
	}
	for i, h := range headers {
		if h.IDR() != (i%8 == 0) || int(h.FrameNum) != i%8 {
			t.Errorf("slice %d: key frame %v, frame number %d", i, h.IDR(), h.FrameNum)
		}
		if want := map[bool]uint8{true: SliceI, false: SliceP}[h.IDR()]; h.Type != want {
			t.Errorf("slice %d: kind %d", i, h.Type)
		}
	}
}

func TestHigh(t *testing.T) {
	headers, sps, pps := walk(t, stream(t, "high.264"))
	// x264 sends its scaling lists with the picture parameters.
	if sps.ProfileIDC != 100 || sps.MaxNumRefFrames != 3 || sps.HasScaling || !pps.hasScaling {
		t.Errorf("profile %d, %d reference frames, scaling %v and %v", sps.ProfileIDC, sps.MaxNumRefFrames, sps.HasScaling, pps.hasScaling)
	}
	if !pps.CABAC || !pps.Transform8x8Mode || !pps.WeightedPred || pps.NumRefIdxL0 != 3 {
		t.Errorf("CABAC %v, 8x8 transform %v, weighted %v, %d references", pps.CABAC, pps.Transform8x8Mode, pps.WeightedPred, pps.NumRefIdxL0)
	}
	// The lists of the JVT, which are the defaults of the standard: the
	// first coefficient, and the last.
	sc := pps.Scaling(sps)
	if sc.L4[0][0] != 6 || sc.L4[0][15] != 42 || sc.L4[3][0] != 10 || sc.L4[5][15] != 34 || sc.L8[0][0] != 6 || sc.L8[0][63] != 42 || sc.L8[1][0] != 9 || sc.L8[1][63] != 35 {
		t.Errorf("scaling lists %v %v", sc.L4, sc.L8)
	}
	if sc.L4[0][1] != 13 || sc.L4[0][4] != 13 || sc.L4[0][2] != 20 || sc.L4[0][3] != 28 {
		t.Errorf("the first row of the first list is %v", sc.L4[0][:4])
	}
	if len(headers) != 16 {
		t.Fatalf("%d slices, want 16", len(headers))
	}
	// As ffmpeg's trace_headers reads the first three.
	if h := headers[0]; !h.IDR() || h.Type != SliceI || h.QPDelta != 5 || h.DataBitOffset != 34 {
		t.Errorf("slice 0: %+v", h)
	}
	if h := headers[1]; h.Type != SliceP || h.FrameNum != 1 || h.NumRefIdx[0] != 1 || len(h.Mods[0]) != 0 || !h.HasWeights || h.Weights[0][0].Luma || h.QPDelta != 5 || h.DataBitOffset != 38 {
		t.Errorf("slice 1: %+v", h)
	}
	h := headers[2]
	if h.FrameNum != 2 || h.NumRefIdx[0] != 3 || h.DataBitOffset != 66 || h.Adaptive {
		t.Errorf("slice 2: %+v", h)
	}
	if want := []RefMod{{0, 0}, {0, 15}, {0, 0}}; len(h.Mods[0]) != 3 || h.Mods[0][0] != want[0] || h.Mods[0][1] != want[1] || h.Mods[0][2] != want[2] {
		t.Errorf("slice 2 reorders by %v, want %v", h.Mods[0], want)
	}
	if w := h.Weights[0]; len(w) != 3 || w[0].Luma || !w[1].Luma || w[1].LumaWeight != 1 || w[1].LumaOffset != -1 || w[1].Chroma || w[2].Luma {
		t.Errorf("slice 2 weights %+v", w)
	}
}

// x264 puts a picture in a list twice to weight it in two ways.
func TestListWithAPictureTwice(t *testing.T) {
	sps := &SPS{Log2MaxFrameNum: 4, MaxNumRefFrames: 3}
	var refs Refs
	a, b := &Picture{ID: 0, FrameNum: 0, Ref: true}, &Picture{ID: 1, FrameNum: 1, Ref: true}
	refs.pics = []*Picture{a, b}
	refs.started = true
	h := &SliceHeader{NALType: 1, RefIDC: 2, FrameNum: 2, NumRefIdx: [2]uint8{3}, Mods: [2][]RefMod{{{0, 0}, {0, 15}, {0, 0}}}}
	if _, _, err := refs.Start(h, sps); err != nil {
		t.Fatal(err)
	}
	list, err := refs.List0(h, sps)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0] != b || list[1] != b || list[2] != a {
		t.Errorf("the list is %v", list)
	}
}

func TestSlicesOfAPicture(t *testing.T) {
	headers, sps, _ := walk(t, stream(t, "slices.264"))
	if len(headers) != 48 {
		t.Fatalf("%d slices, want three for each of 16 pictures", len(headers))
	}
	for i, h := range headers {
		if (h.FirstMb == 0) != (i%3 == 0) || int(h.FrameNum) != i/3 {
			t.Errorf("slice %d begins at macroblock %d of frame %d", i, h.FirstMb, h.FrameNum)
		}
	}
	if sps.MaxNumRefFrames != 4 {
		t.Errorf("%d reference frames", sps.MaxNumRefFrames)
	}
}

func TestBFramesAreRead(t *testing.T) {
	var sets Sets
	kinds := map[uint8]int{}
	for unit := range h264.Units(stream(t, "bframes.264")) {
		switch h264.Type(unit) {
		case h264.SPS:
			s, err := ParseSPS(unit)
			if err != nil {
				t.Fatal(err)
			}
			sets.PutSPS(s)
		case h264.PPS:
			p, err := ParsePPS(unit)
			if err != nil {
				t.Fatal(err)
			}
			sets.PutPPS(p)
		case h264.Slice, h264.IDR:
			h, _, _, err := ParseSliceHeader(unit, &sets)
			if err != nil {
				t.Fatal(err)
			}
			kinds[h.Type]++
		}
	}
	if kinds[SliceI] != 1 || kinds[SliceB] == 0 || kinds[SliceI]+kinds[SliceP]+kinds[SliceB] != 16 {
		t.Errorf("the slices are %v", kinds)
	}
}

func TestWhatIsMissing(t *testing.T) {
	data := stream(t, "baseline.264")
	var sets Sets
	var refs Refs
	n := 0
	for unit := range h264.Units(data) {
		if k := h264.Type(unit); k != h264.Slice && k != h264.IDR {
			if n == 0 {
				continue
			}
			if k == h264.SPS {
				s, _ := ParseSPS(unit)
				sets.PutSPS(s)
			} else if k == h264.PPS {
				p, _ := ParsePPS(unit)
				sets.PutPPS(p)
			}
			continue
		}
		n++
		h, sps, _, err := ParseSliceHeader(unit, &sets)
		switch {
		case n <= 8:
			// The parameter sets at the start were not taken.
			if !errors.Is(err, ErrMissingSet) {
				t.Fatalf("slice %d without its parameter sets: %v", n, err)
			}
		case n == 9:
			// The second key frame, with its sets, is left out too: the
			// picture after it has nothing to refer to.
			if err != nil {
				t.Fatal(err)
			}
		case n == 10:
			if _, _, err := refs.Start(h, sps); !errors.Is(err, ErrMissingRef) {
				t.Fatalf("a stream that starts without a key frame: %v", err)
			}
			return
		}
	}
}

func TestGapInFrameNumbers(t *testing.T) {
	sps := &SPS{Log2MaxFrameNum: 4, MaxNumRefFrames: 1, POCType: 2}
	var refs Refs
	step := func(nal uint8, frame uint32) bool {
		h := &SliceHeader{NALType: nal, RefIDC: 2, FrameNum: frame, NumRefIdx: [2]uint8{1}}
		cur, gap, err := refs.Start(h, sps)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := refs.Finish(h, sps, cur); err != nil {
			t.Fatal(err)
		}
		return gap
	}
	if step(5, 0) || step(1, 1) || step(1, 2) {
		t.Error("a gap where there is none")
	}
	if !step(1, 4) {
		t.Error("no gap though frame 3 is missing")
	}
	for f := uint32(5); f < 16; f++ {
		step(1, f)
	}
	if step(1, 0) {
		t.Error("a gap where the frame number wraps")
	}
}

// sized is a baseline parameter set of so many macroblocks, of which so
// many pairs of pixels are cropped at the right and at the bottom.
func sized(widthMbs, heightMbs, cropRight, cropBottom uint32) []byte {
	var b []byte
	n := 0
	bit := func(v uint32) {
		if n%8 == 0 {
			b = append(b, 0)
		}
		b[n/8] |= byte(v&1) << (7 - n%8)
		n++
	}
	ue := func(v uint32) {
		size := bits.Len32(v + 1)
		for range size - 1 {
			bit(0)
		}
		for i := size - 1; i >= 0; i-- {
			bit((v + 1) >> i)
		}
	}
	ue(0) // the ID
	ue(0) // frame numbers of 4 bits
	ue(2) // the order is that of decoding
	ue(1) // one reference picture
	bit(0)
	ue(widthMbs - 1)
	ue(heightMbs - 1)
	bit(1) // frames only
	bit(1)
	bit(1) // cropped
	ue(0)
	ue(cropRight)
	ue(0)
	ue(cropBottom)
	bit(0) // no usability information
	bit(1)
	unit := []byte{0x67, 66, 0xc0, 62}
	for _, v := range b {
		if k := len(unit); v <= 3 && unit[k-1] == 0 && unit[k-2] == 0 {
			unit = append(unit, 3)
		}
		unit = append(unit, v)
	}
	return unit
}

func TestSizes(t *testing.T) {
	for _, tc := range []struct {
		mbs, crop [2]uint32
		w, h      int
		fits      bool // in 3840x2160
	}{
		{[2]uint32{120, 68}, [2]uint32{0, 4}, 1920, 1080, true},
		{[2]uint32{240, 135}, [2]uint32{0, 0}, 3840, 2160, true},
		{[2]uint32{320, 180}, [2]uint32{0, 0}, 5120, 2880, false},
		{[2]uint32{512, 512}, [2]uint32{0, 0}, 8192, 8192, false},
		// Shown small, but not decoded so.
		{[2]uint32{512, 512}, [2]uint32{4088, 4088}, 16, 16, false},
		{[2]uint32{241, 135}, [2]uint32{8, 0}, 3840, 2160, false},
	} {
		s, err := ParseSPS(sized(tc.mbs[0], tc.mbs[1], tc.crop[0], tc.crop[1]))
		if err != nil {
			t.Errorf("%v: %v", tc.mbs, err)
			continue
		}
		if s.Width() != tc.w || s.Height() != tc.h || s.Fits(3840, 2160) != tc.fits {
			t.Errorf("%v cropped by %v: %dx%d, fits %v", tc.mbs, tc.crop, s.Width(), s.Height(), s.Fits(3840, 2160))
		}
	}
	for _, mbs := range [][2]uint32{{513, 1}, {1, 513}} {
		if _, err := ParseSPS(sized(mbs[0], mbs[1], 0, 0)); err == nil {
			t.Errorf("%v macroblocks are taken", mbs)
		}
	}
	// 1080 is not a whole number of macroblocks.
	if s, err := ParseSPS(sized(120, 68, 0, 4)); err != nil || !s.Fits(1920, 1080) {
		t.Errorf("1920x1080 does not fit itself: %v", err)
	}
}

func TestMalformed(t *testing.T) {
	for _, unit := range [][]byte{nil, {0x67}, {0x67, 66, 0, 30}, {0x67, 66, 0, 30, 0xff}, {0x68}, {0x68, 0x00}, {0x65}, {0x65, 0x00, 0x00, 0x00}} {
		if s, err := ParseSPS(unit); err == nil {
			t.Errorf("%x is a sequence parameter set: %+v", unit, s)
		}
		if p, err := ParsePPS(unit); err == nil && len(unit) < 3 {
			t.Errorf("%x is a picture parameter set: %+v", unit, p)
		}
		if h, _, _, err := ParseSliceHeader(unit, &Sets{}); err == nil {
			t.Errorf("%x is a slice: %+v", unit, h)
		}
	}
}

func TestPayload(t *testing.T) {
	got := Payload(nil, []byte{0x65, 0, 0, 3, 1, 0, 0, 3, 0, 0, 3, 3, 0, 0})
	want := []byte{0, 0, 1, 0, 0, 0, 0, 3, 0, 0}
	if string(got) != string(want) {
		t.Errorf("%x, want %x", got, want)
	}
}

// What strangers send is read without a panic, whatever it is.
func FuzzStream(f *testing.F) {
	for _, name := range []string{"baseline.264", "high.264", "bframes.264", "slices.264"} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data[:min(len(data), 2500)])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var sets Sets
		var refs Refs
		var sps *SPS
		var cur *Picture
		var last *SliceHeader
		n := 0
		for unit := range h264.Units(data) {
			switch h264.Type(unit) {
			case h264.SPS:
				if s, err := ParseSPS(unit); err == nil {
					if s.Width() <= 0 || s.Width() > 16*maxMbs || s.Height() <= 0 || s.Height() > 16*maxMbs {
						t.Fatalf("a picture of %dx%d", s.Width(), s.Height())
					}
					sets.PutSPS(s)
				}
			case h264.PPS:
				if p, err := ParsePPS(unit); err == nil {
					sets.PutPPS(p)
					if s := sets.SPS(p.SPSID); s != nil {
						p.Scaling(s)
					}
				}
			case h264.Slice, h264.IDR:
				h, s, _, err := ParseSliceHeader(unit, &sets)
				if err != nil {
					continue
				}
				if h.DataBitOffset < 8 || h.DataBitOffset > 8*len(unit) {
					t.Fatalf("the data of a slice of %d bytes begins at bit %d", len(unit), h.DataBitOffset)
				}
				if h.FirstMb == 0 || cur == nil {
					if cur != nil {
						cur.ID = n
						if _, err := refs.Finish(last, sps, cur); err != nil {
							refs.Reset()
						}
						cur = nil
					}
					n++
					if cur, _, err = refs.Start(h, s); err != nil {
						cur = nil
						continue
					}
					sps = s
				}
				last = h
				if h.Type == SliceP {
					if list, err := refs.List0(h, s); err == nil && len(list) != int(h.NumRefIdx[0]) {
						t.Fatalf("a list of %d pictures for %d", len(list), h.NumRefIdx[0])
					}
				}
				if len(refs.Pictures()) > 16 {
					t.Fatalf("%d reference pictures", len(refs.Pictures()))
				}
			}
		}
	})
}
