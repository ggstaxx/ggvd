// Command benchdec measures decoders: several streams at once, as a call
// with several people has, each given its packets at their rate. It
// says how long a packet takes and how much of the processor all of it
// takes.
//
//	go run ./internal/cmd/bench -encoder vaapi-high -size 1280x720 -o in.264
//	go run ./internal/cmd/benchdec -decoder vaapi -streams 4 -i in.264
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
)

func main() {
	var (
		name    = flag.String("decoder", "vaapi", "vaapi, vaapi-dmabuf or openh264")
		in      = flag.String("i", "", "the H.264 stream to decode, a picture a frame")
		streams = flag.Int("streams", 1, "decoders at once")
		fps     = flag.Int("fps", 30, "frames a second")
		rounds  = flag.Int("rounds", 1, "times the stream is decoded over")
	)
	flag.Parse()
	data, err := os.ReadFile(*in)
	if err != nil {
		fail(err)
	}
	packets := split(data)
	if len(packets) == 0 || !h264.IsKey(packets[0]) {
		fail(fmt.Errorf("%s does not begin with a key frame", *in))
	}

	decoders := make([]ggvd.Decoder, *streams)
	for i := range decoders {
		switch *name {
		case "vaapi":
			decoders[i], err = vaapi.NewDecoder(vaapi.DecoderOptions{})
		case "vaapi-dmabuf":
			decoders[i], err = vaapi.NewDecoder(vaapi.DecoderOptions{DMABuf: true})
		case "openh264":
			decoders[i], err = openh264.NewDecoder(openh264.DecoderOptions{})
		default:
			err = fmt.Errorf("no decoder %q", *name)
		}
		if err != nil {
			fail(err)
		}
		defer decoders[i].Close()
	}

	var mu sync.Mutex
	var times []time.Duration
	pictures, late := 0, 0
	period := time.Second / time.Duration(*fps)
	var wg sync.WaitGroup
	start := time.Now()
	startCPU := cpu()
	for i, dec := range decoders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The streams are not in step with each other.
			offset := period * time.Duration(i) / time.Duration(len(decoders))
			var own []time.Duration
			n, behind, shown := 0, 0, 0
			for range *rounds {
				for _, p := range packets {
					due := start.Add(offset + time.Duration(n)*period)
					time.Sleep(time.Until(due))
					t0 := time.Now()
					f, err := dec.Decode(ggvd.Packet{Data: p})
					took := time.Since(t0)
					if err != nil {
						fail(fmt.Errorf("stream %d, packet %d: %w", i, n, err))
					}
					if f != nil {
						shown++
						f.Release()
					}
					own = append(own, took)
					if time.Since(due) > period {
						behind++
					}
					n++
				}
			}
			mu.Lock()
			times = append(times, own...)
			pictures += shown
			late += behind
			mu.Unlock()
		}()
	}
	wg.Wait()
	wall, used := time.Since(start), cpu()-startCPU
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	at := func(q float64) time.Duration { return times[int(q*float64(len(times)-1))] }
	fmt.Printf("%s, %d streams of %d packets at %d a second: %d pictures\n", *name, *streams, len(times) / *streams, *fps, pictures)
	fmt.Printf("a packet: median %.2f ms, 95%% %.2f ms, longest %.2f ms; %d done a frame late or more\n", ms(at(0.5)), ms(at(0.95)), ms(at(1)), late)
	fmt.Printf("processor: %.1f%% of one core in all, %.2f ms a picture\n", 100*float64(used)/float64(wall), ms(used)/float64(max(pictures, 1)))
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// split cuts a stream into its pictures, each with the units before its
// slices.
func split(data []byte) [][]byte {
	var out [][]byte
	var cur []byte
	slices := false
	for unit := range h264.Units(data) {
		k := h264.Type(unit)
		slice := k == h264.Slice || k == h264.IDR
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

func fail(err error) {
	fmt.Fprintln(os.Stderr, "benchdec:", err)
	os.Exit(1)
}
