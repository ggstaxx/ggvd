//go:build linux

package portal

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
)

// The video of a node of the session's PipeWire is read:
// GGVD_TEST_PIPEWIRE_NODE is its number, as pw-dump or wpctl give it. A
// node of test pictures is made with GStreamer:
//
//	gst-launch-1.0 videotestsrc ! video/x-raw,format=BGRx,width=640,height=360 ! pipewiresink
func TestStreamOfNode(t *testing.T) {
	node, err := strconv.Atoi(os.Getenv("GGVD_TEST_PIPEWIRE_NODE"))
	if err != nil {
		t.Skip("GGVD_TEST_PIPEWIRE_NODE names no node")
	}
	s, err := openStream(-1, uint32(node))
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	var last time.Duration
	for n := range 10 {
		select {
		case f := <-s.frames:
			rgba := ggvd.NewFrame(ggvd.FormatRGBA, f.Width, f.Height)
			if err := ggvd.Convert(rgba, f); err != nil {
				t.Fatal(err)
			}
			mid := rgba.Planes[0].Data[f.Height/2*rgba.Planes[0].Stride+4*(f.Width/2):]
			t.Logf("frame %d: %v %dx%d at %v, red %d green %d blue %d in the middle", n, f.Format, f.Width, f.Height, f.PTS, mid[0], mid[1], mid[2])
			if err := f.Check(); err != nil {
				t.Fatal(err)
			}
			if n > 0 && f.PTS <= last {
				t.Errorf("frame %d at %v, after %v", n, f.PTS, last)
			}
			last = f.PTS
			f.Release()
		case <-s.failed:
			t.Fatal(s.err)
		case <-time.After(5 * time.Second):
			t.Fatal("no frame in five seconds")
		}
	}
}
