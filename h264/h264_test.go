package h264_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/ggstaxx/ggvd/h264"
)

func TestUnits(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		want [][]byte
	}{
		{"none", nil, nil},
		{"no start code", []byte{1, 2, 3}, nil},
		{"one", []byte{0, 0, 0, 1, 0x67, 1, 2}, [][]byte{{0x67, 1, 2}}},
		{"short start code", []byte{0, 0, 1, 0x68, 9}, [][]byte{{0x68, 9}}},
		{"three", []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x65, 3, 4}, [][]byte{{0x67, 1}, {0x68, 2}, {0x65, 3, 4}}},
		{"escaped zeros stay", []byte{0, 0, 1, 0x65, 0, 0, 3, 1, 7}, [][]byte{{0x65, 0, 0, 3, 1, 7}}},
		{"trailing zeros", []byte{0, 0, 1, 0x65, 8, 0, 0, 0}, [][]byte{{0x65, 8}}},
		{"empty unit", []byte{0, 0, 1, 0, 0, 1, 0x41, 5}, [][]byte{{0x41, 5}}},
	} {
		got := slices.Collect(h264.Units(c.data))
		if !slices.EqualFunc(got, c.want, bytes.Equal) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUnitsStops(t *testing.T) {
	n := 0
	for range h264.Units([]byte{0, 0, 1, 0x67, 0, 0, 1, 0x68, 0, 0, 1, 0x65}) {
		n++
		break
	}
	if n != 1 {
		t.Errorf("%d units after a break", n)
	}
}

func TestKeyAndParameterSets(t *testing.T) {
	key := []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x65, 3}
	delta := []byte{0, 0, 0, 1, 0x41, 3}
	if !h264.IsKey(key) || h264.IsKey(delta) {
		t.Errorf("IsKey is %v for a key frame and %v for another", h264.IsKey(key), h264.IsKey(delta))
	}
	sps, pps := h264.ParameterSets(key)
	if !bytes.Equal(sps, []byte{0x67, 1}) || !bytes.Equal(pps, []byte{0x68, 2}) {
		t.Errorf("parameter sets %v and %v", sps, pps)
	}
	if sps, pps := h264.ParameterSets(delta); sps != nil || pps != nil {
		t.Errorf("parameter sets %v and %v of a frame without", sps, pps)
	}
	if h264.Type(nil) != 0 || h264.Type([]byte{0x65}) != h264.IDR {
		t.Error("Type")
	}
}
