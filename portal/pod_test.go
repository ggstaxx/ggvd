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
