package portal

import (
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/ggstaxx/ggvd"
)

// The bytes that the macros of PipeWire 1.6 headers build for the same
// parameters, on a little-endian machine.
const (
	cEnumFormat = "e00000000f0000000300040003000000010000000000000004000000030000000200000000000000020000000000000004000000030000000100000000000000010002000000000024000000130000000300000000000000040000000300000008000000080000000c000000070000000b00000000000000030002000000000028000000130000000100000000000000080000000a000000800700003804000001000000010000000040000000400000040002000000000028000000130000000100000000000000080000000b00000000000000010000000000000001000000e803000001000000"
	cBuffers    = "200000000f0000000400040005000000060000000000000004000000040000000600000000000000"
	cMeta       = "380000000f0000000500040006000000010000000000000004000000030000000100000000000000020000000000000004000000040000002000000000000000"
	// spa_format_video_raw_build for BGRA, 1280x720, 60 frames a second.
	cFormat = "800000000f0000000300040004000000010000000000000004000000030000000200000000000000020000000000000004000000030000000100000000000000010002000000000004000000030000000c000000000000000300020000000000080000000a00000000050000d00200000400020000000000080000000b0000003c00000001000000"
)

func littleEndian(t *testing.T) {
	t.Helper()
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("the bytes to compare with are of a little-endian machine")
	}
}

func TestPodsAreWhatCBuilds(t *testing.T) {
	littleEndian(t)
	for _, c := range []struct {
		name string
		got  []byte
		want string
	}{
		{"EnumFormat", enumFormat(), cEnumFormat},
		{"Buffers", buffersParam(), cBuffers},
		{"Meta", metaParam(), cMeta},
		{"EnumFormat of DMA-BUFs", enumFormatDMA(), cEnumFormatDMA},
		{"Buffers of DMA-BUFs", buffersParamDMA(), cBuffersDMA},
	} {
		if got := hex.EncodeToString(c.got); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestParseFormat(t *testing.T) {
	littleEndian(t)
	pod, err := hex.DecodeString(cFormat)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := parseFormat(pod)
	if !ok || f.format != ggvd.FormatBGRA || f.width != 1280 || f.height != 720 {
		t.Errorf("parsed %+v, %v", f, ok)
	}
	// What was offered is a format too, of choices: the first of each.
	offered, _ := hex.DecodeString(cEnumFormat)
	f, ok = parseFormat(offered)
	if !ok || f.format != ggvd.FormatBGRX || f.width != 1920 || f.height != 1080 {
		t.Errorf("parsed %+v, %v from choices", f, ok)
	}
	if f.dmabuf {
		t.Error("a format without a modifier was taken for DMA-BUFs")
	}
	// One with a modifier is of DMA-BUFs.
	gpu, _ := hex.DecodeString(cFormatDMA)
	f, ok = parseFormat(gpu)
	if !ok || f.format != ggvd.FormatBGRX || f.width != 1920 || f.height != 1080 || !f.dmabuf || f.modifier != 0 {
		t.Errorf("parsed %+v, %v from a format of DMA-BUFs", f, ok)
	}
	// Cut short anywhere, it is refused and nothing is read past it.
	for n := range len(pod) {
		if _, ok := parseFormat(pod[:n]); ok {
			t.Errorf("a format of %d of its %d bytes was taken", n, len(pod))
		}
	}
	// A format that was not asked for.
	other := append([]byte(nil), pod...)
	binary.NativeEndian.PutUint32(other[80:], 2) // I420
	if _, ok := parseFormat(other); ok {
		t.Error("I420 was taken")
	}
}

// The same for video in GPU memory: the modifier is a property that the
// other side must have (spa_pod_builder_prop with
// SPA_POD_PROP_FLAG_MANDATORY), and the format is what
// spa_format_video_raw_build makes with SPA_VIDEO_FLAG_MODIFIER.
const (
	cEnumFormatDMA = "f80000000f0000000300040003000000010000000000000004000000030000000200000000000000020000000000000004000000030000000100000000000000010002000000000024000000130000000300000000000000040000000300000008000000080000000c000000070000000b00000000000000020002000800000008000000050000000000000000000000030002000000000028000000130000000100000000000000080000000a000000800700003804000001000000010000000040000000400000040002000000000028000000130000000100000000000000080000000b00000000000000010000000000000001000000e803000001000000"
	cBuffersDMA    = "500000000f000000040004000500000001000000000000001c000000130000000100000000000000040000000400000008000000020000002000000000000000060000000000000004000000040000000800000000000000"
	cFormatDMA     = "980000000f00000003000400040000000100000000000000040000000300000002000000000000000200000000000000040000000300000001000000000000000100020000000000040000000300000008000000000000000300020000000000080000000a00000080070000380400000400020000000000080000000b0000003c00000001000000020002000800000008000000050000000000000000000000"
)

func TestOffersLinear(t *testing.T) {
	littleEndian(t)
	for _, c := range []struct {
		name string
		pod  string
		want bool
	}{
		{"what this package asks for in GPU memory", cEnumFormatDMA, true},
		{"what it asks for in mapped memory", cEnumFormat, false},
		{"a format of DMA-BUFs", cFormatDMA, true},
		{"the DMA-BUFs of a portal", cPortalDMA, true},
		{"the same without the linear modifier", cPortalTiled, false},
	} {
		pod, err := hex.DecodeString(c.pod)
		if err != nil {
			t.Fatal(err)
		}
		if got := offersLinear(pod); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
		// Cut short anywhere, nothing is read past it.
		for n := range len(pod) {
			if offersLinear(pod[:n]) {
				t.Errorf("%s: taken with %d of its %d bytes", c.name, n, len(pod))
			}
		}
	}
}

// What a portal offers, as a C program builds it: one format, and a
// choice of modifiers that is not settled.
const cPortalDMA = "f80000000f0000000300040003000000010000000000000004000000030000000200000000000000020000000000000004000000030000000100000000000000010002000000000004000000030000000c000000000000000200020018000000300000001300000003000000000000000800000005000000010000000000000101000000000000010000000000000000ffffffffffffff000300020000000000080000000a00000080070000380400000400020000000000080000000b0000000000000001000000050002000000000028000000130000000100000000000000080000000b000000780000000100000001000000010000007800000001000000"

// What a portal offers, as a C program builds it: one format, and a
// choice of modifiers that is not settled.
const cPortalTiled = "f80000000f0000000300040003000000010000000000000004000000030000000200000000000000020000000000000004000000030000000100000000000000010002000000000004000000030000000c000000000000000200020018000000300000001300000003000000000000000800000005000000010000000000000101000000000000010200000000000001ffffffffffffff000300020000000000080000000a00000080070000380400000400020000000000080000000b0000000000000001000000050002000000000028000000130000000100000000000000080000000b000000780000000100000001000000010000007800000001000000"
