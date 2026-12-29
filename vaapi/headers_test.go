package vaapi

import (
	"bytes"
	"testing"
)

func TestExpGolomb(t *testing.T) {
	// The codes of the standard's table 9-2, as bit strings.
	for v, want := range map[uint32]string{0: "1", 1: "010", 2: "011", 3: "00100", 6: "00111", 7: "0001000", 15: "000010000"} {
		var w bits
		w.ue(v)
		if got := bitString(&w); got != want {
			t.Errorf("ue(%d) is %s, want %s", v, got, want)
		}
	}
	for v, want := range map[int32]string{0: "1", 1: "010", -1: "011", 2: "00100", -2: "00101", 3: "00110"} {
		var w bits
		w.se(v)
		if got := bitString(&w); got != want {
			t.Errorf("se(%d) is %s, want %s", v, got, want)
		}
	}
}

// bitString is the bits written so far.
func bitString(w *bits) string {
	var s []byte
	n := 8*len(w.b) - int(w.free)
	for i := range n {
		s = append(s, '0'+w.b[i/8]>>(7-i%8)&1)
	}
	return string(s)
}

func TestBitsAcrossBytes(t *testing.T) {
	var w bits
	w.u(3, 0b101)
	w.u(8, 0xff)
	w.u(32, 0x12345678)
	w.trailing()
	want := []byte{0b10111111, 0b11100010, 0b01000110, 0b10001010, 0b11001111, 0b00010000}
	if !bytes.Equal(w.b, want) {
		t.Errorf("got %08b, want %08b", w.b, want)
	}
}

func TestNALEscapes(t *testing.T) {
	got := nal(0x67, []byte{0, 0, 0, 5, 0, 0, 1, 0, 0, 3, 0, 0, 4})
	want := []byte{0, 0, 0, 1, 0x67, 0, 0, 3, 0, 5, 0, 0, 3, 1, 0, 0, 3, 3, 0, 0, 4}
	if !bytes.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLevel(t *testing.T) {
	for _, c := range []struct {
		w, h, fps int
		want      uint32
	}{
		{640, 360, 30, 30},
		{1280, 720, 30, 31},
		{1280, 720, 60, 32},
		{1920, 1080, 30, 40},
		{1920, 1080, 60, 42},
		{2560, 1440, 30, 50},
		{3840, 2160, 30, 51},
		{3840, 2160, 60, 52},
		{5120, 2880, 30, 60},
		{5120, 2880, 60, 60},
		{7680, 4320, 30, 60},
		{7680, 4320, 60, 61},
		{7680, 4320, 120, 62},
		{8192, 8192, 120, 62},
	} {
		if got := levelFor(c.w, c.h, c.fps); got != c.want {
			t.Errorf("%dx%d at %d: level %d, want %d", c.w, c.h, c.fps, got, c.want)
		}
	}
}
