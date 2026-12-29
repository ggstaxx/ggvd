// Command bench measures an encoder: how long each frame takes, how much
// of the processor, and how many bits. It writes what it coded, and the
// pictures it coded from, for another program to compare.
//
//	go run ./internal/cmd/bench -encoder openh264 -size 1920x1080 -fps 30 \
//		-bitrate 4000000 -frames 300 -o out.264 -raw in.yuv
//
// The pictures are those of ggvdtest.Draw, or raw I420 from -i. With
// -pace the frames are given at their rate, as a call gives them, which
// is what the share of the processor is to be read from.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"syscall"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/openh264"
)

func main() {
	var (
		name    = flag.String("encoder", "openh264", "openh264, openh264-high or vaapi")
		size    = flag.String("size", "1920x1080", "width x height")
		fps     = flag.Int("fps", 30, "frames a second")
		bitrate = flag.Int("bitrate", 4_000_000, "bits a second")
		frames  = flag.Int("frames", 300, "frames to code")
		in      = flag.String("i", "", "raw I420 to code, instead of the test pictures")
		out     = flag.String("o", "", "write the stream here")
		raw     = flag.String("raw", "", "write the pictures coded from here, as raw I420")
		pace    = flag.Bool("pace", false, "give the frames at their rate")
		camera  = flag.Bool("camera", false, "say the content is a camera's")
		threads = flag.Int("threads", 0, "threads, for openh264")
		decode  = flag.Bool("decode", false, "decode each packet too, with openh264")
	)
	flag.Parse()
	var w, h int
	if _, err := fmt.Sscanf(*size, "%dx%d", &w, &h); err != nil {
		fail(err)
	}
	cfg := ggvd.EncoderConfig{Width: w, Height: h, FrameRate: *fps, Bitrate: *bitrate}
	if *camera {
		cfg.Content = ggvd.ContentCamera
	}
	enc, err := newEncoder(*name, cfg, *threads)
	if err != nil {
		fail(err)
	}
	defer enc.Close()
	var dec ggvd.Decoder
	if *decode {
		if dec, err = openh264.NewDecoder(openh264.DecoderOptions{}); err != nil {
			fail(err)
		}
	}

	var input io.Reader
	if *in != "" {
		f, err := os.Open(*in)
		if err != nil {
			fail(err)
		}
		defer f.Close()
		input = f
	}
	var outFile, rawFile *os.File
	if *out != "" {
		if outFile, err = os.Create(*out); err != nil {
			fail(err)
		}
		defer outFile.Close()
	}
	if *raw != "" {
		if rawFile, err = os.Create(*raw); err != nil {
			fail(err)
		}
		defer rawFile.Close()
	}

	rgb := ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	yuv := ggvd.NewFrame(ggvd.FormatI420, w, h)
	var encode, decodeTimes []time.Duration
	var encodeCPU time.Duration
	bits := 0
	start := time.Now()
	startCPU := cpu()
	for n := range *frames {
		src := rgb
		if input != nil {
			if !readI420(input, yuv) {
				break
			}
			src = yuv
		} else {
			ggvdtest.Draw(rgb, n)
			if rawFile != nil {
				if err := ggvd.Convert(yuv, rgb); err != nil {
					fail(err)
				}
				writeI420(rawFile, yuv)
			}
		}
		src.PTS = time.Duration(n) * time.Second / time.Duration(*fps)
		if *pace {
			time.Sleep(time.Until(start.Add(src.PTS)))
		}
		c0, t0 := cpu(), time.Now()
		pkt, err := enc.Encode(src)
		encode = append(encode, time.Since(t0))
		encodeCPU += cpu() - c0
		if err != nil {
			fail(err)
		}
		bits += 8 * len(pkt.Data)
		if outFile != nil {
			outFile.Write(pkt.Data)
		}
		if dec != nil {
			t0 := time.Now()
			f, err := dec.Decode(pkt)
			decodeTimes = append(decodeTimes, time.Since(t0))
			if err != nil {
				fail(err)
			}
			f.Release()
		}
	}
	n := len(encode)
	if n == 0 {
		fail(fmt.Errorf("no frames"))
	}
	wall := time.Since(start)
	fmt.Printf("%s %dx%d at %d fps, %d frames\n", *name, w, h, *fps, n)
	fmt.Printf("  bitrate  %d kbit/s (asked %d)\n", bits/1000**fps/n, *bitrate/1000)
	fmt.Printf("  encode   median %v, 95%% %v, worst %v\n", at(encode, 0.5), at(encode, 0.95), at(encode, 1))
	fmt.Printf("  cpu      %v a frame in Encode: %.0f%% of one processor at %d fps\n",
		(encodeCPU / time.Duration(n)).Round(10*time.Microsecond), 100*encodeCPU.Seconds()/float64(n)*float64(*fps), *fps)
	if *pace {
		fmt.Printf("  process  %.0f%% of one processor over %v, drawing the pictures included\n", 100*(cpu()-startCPU).Seconds()/wall.Seconds(), wall.Round(time.Millisecond))
	}
	if dec != nil {
		fmt.Printf("  decode   median %v, 95%% %v, worst %v\n", at(decodeTimes, 0.5), at(decodeTimes, 0.95), at(decodeTimes, 1))
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "bench:", err)
	os.Exit(1)
}

// cpu is the processor time the process has used, on all its threads.
func cpu() time.Duration {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func at(d []time.Duration, p float64) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(float64(len(s)-1)*p)].Round(10 * time.Microsecond)
}

func readI420(r io.Reader, f *ggvd.Frame) bool {
	for i := range 3 {
		if _, err := io.ReadFull(r, f.Planes[i].Data); err != nil {
			return false
		}
	}
	return true
}

func writeI420(w io.Writer, f *ggvd.Frame) {
	for i := range 3 {
		w.Write(f.Planes[i].Data)
	}
}
