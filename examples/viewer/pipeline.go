package main

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/portal"
	"github.com/ggstaxx/ggvd/vaapi"
	"github.com/ggstaxx/ggvd/videotoolbox"
	"github.com/ggstaxx/ggvd/videoview"
	"github.com/ggstaxx/ggvd/wlcapture"
)

// settings are what a pipeline is made from.
type settings struct {
	source        string
	encoder       string
	width, height int
	frameRate     int
	bitrate       int
	// system opens the screens and windows of macOS and Windows, by
	// their names among the sources.
	system map[string]func() (ggvd.Source, error)
}

// stats are what the last half second cost.
type stats struct {
	encoder       string
	width, height int
	frames        float64 // a second
	bits          float64 // a second
	encode        time.Duration
	decode        time.Duration
	keys          int
	// direct says that the window draws the frames from GPU memory.
	direct bool
}

func (s stats) line() string {
	if s.width == 0 {
		return "No frames yet"
	}
	if s.encoder == "" {
		how := "copied to the window"
		if s.direct {
			how = "drawn from GPU memory"
		}
		return fmt.Sprintf("%dx%d, %.0f frames a second, not encoded, %s", s.width, s.height, s.frames, how)
	}
	how := ""
	if s.direct {
		how = ", drawn from GPU memory"
	}
	return fmt.Sprintf("%dx%d, %.0f frames a second, %s: %.0f kbit/s, %.1f ms to encode and %.1f ms to decode a frame, %d key frames%s",
		s.width, s.height, s.frames, s.encoder, s.bits/1000, s.encode.Seconds()*1000, s.decode.Seconds()*1000, s.keys, how)
}

// pipeline moves frames from a source through an encoder and a decoder
// to a video, on a goroutine of its own.
type pipeline struct {
	settings
	video *videoview.Video

	// What the window asks for, taken up at the next frame.
	wantBitrate atomic.Int64
	wantKey     atomic.Bool
}

func newPipeline(s settings, video *videoview.Video) *pipeline {
	return &pipeline{settings: s, video: video}
}

func (p *pipeline) setBitrate(bitsPerSecond int) { p.wantBitrate.Store(int64(bitsPerSecond)) }

func (p *pipeline) forceKey() { p.wantKey.Store(true) }

// open opens the source.
func (p *pipeline) open(ctx context.Context) (ggvd.Source, error) {
	// The VA-API encoder takes frames in GPU memory as they are, and so
	// does the window when it shows them as they are.
	gpu := p.encoder != "openh264"
	switch p.source {
	case pattern:
		return ggvdtest.NewSource(p.width, p.height, p.frameRate), nil
	case picker:
		// The dialog of the desktop, and what the user picks in it.
		return portal.Open(ctx, portal.Options{Cursor: true, DMABuf: gpu})
	}
	if open := p.system[p.source]; open != nil {
		return open()
	}
	return wlcapture.Open(wlcapture.Options{Output: p.source, Cursor: true, DMABuf: gpu})
}

// codec makes the encoder asked for, for frames of a size, and a decoder
// for what it writes. Without an encoder the frames are shown as they
// are, and note says why.
func (p *pipeline) codec(width, height int) (enc ggvd.Encoder, dec ggvd.Decoder, name, note string) {
	if p.encoder == "none" {
		return nil, nil, "", ""
	}
	cfg := ggvd.EncoderConfig{Width: width, Height: height, FrameRate: p.frameRate, Bitrate: p.bitrate}
	var errs []error
	if p.encoder == "vaapi" || p.encoder == "auto" {
		e, err := vaapi.NewEncoder(cfg, vaapi.EncoderOptions{Profile: vaapi.High})
		if err == nil {
			enc, name = e, "VA-API"
		}
		errs = append(errs, err)
	}
	if enc == nil && (p.encoder == "videotoolbox" || p.encoder == "auto") {
		e, err := videotoolbox.NewEncoder(cfg, videotoolbox.EncoderOptions{})
		if err == nil {
			enc, name = e, "VideoToolbox"
		}
		errs = append(errs, err)
	}
	if enc == nil && (p.encoder == "openh264" || p.encoder == "auto") {
		e, err := openh264.NewEncoder(cfg, openh264.EncoderOptions{})
		if err == nil {
			enc, name = e, "OpenH264"
		}
		errs = append(errs, err)
	}
	if enc == nil {
		if len(errs) == 0 {
			errs = append(errs, fmt.Errorf("no encoder called %q", p.encoder))
		}
		return nil, nil, "", errors.Join(errs...).Error()
	}
	// Frames in GPU memory, where the window draws them as they are.
	dec, err := auto.NewDecoder(ggvd.H264, auto.DecoderOptions{DMABuf: videoview.DrawsDMABuf()})
	if err != nil {
		enc.Close()
		return nil, nil, "", err.Error()
	}
	return enc, dec, name, ""
}

// run moves frames until the context ends. It reports the numbers twice
// a second, and what goes wrong.
func (p *pipeline) run(ctx context.Context, report func(stats), fail func(string)) {
	src, err := p.open(ctx)
	if err != nil {
		if ctx.Err() == nil {
			fail(err.Error())
		}
		return
	}
	defer src.Close()

	var (
		enc  ggvd.Encoder
		dec  ggvd.Decoder
		name string
		// The size the encoder was made for.
		width, height int
	)
	closeCodec := func() {
		if enc != nil {
			enc.Close()
			dec.Close()
			enc, dec = nil, nil
		}
	}
	defer closeCodec()

	var st stats
	var frames, bytes int
	var encode, decode time.Duration
	since := time.Now()
	for {
		frame, err := src.ReadFrame(ctx)
		if err != nil {
			if ctx.Err() == nil {
				fail(err.Error())
			}
			return
		}
		// An encoder is for one size: a window that was resized has
		// another.
		w, h := frame.Width&^1, frame.Height&^1
		if w != width || h != height {
			closeCodec()
			var note string
			enc, dec, name, note = p.codec(w, h)
			width, height = w, h
			st.keys = 0
			if note != "" {
				fail(note)
			}
		}
		shown := frame
		if enc != nil {
			if bps := p.wantBitrate.Swap(0); bps > 0 {
				enc.SetBitrate(int(bps))
			}
			if p.wantKey.Swap(false) {
				enc.ForceKeyFrame()
			}
			// The encoder takes the even part of a frame of odd size.
			even := *frame
			even.Width, even.Height = w, h
			start := time.Now()
			pkt, err := enc.Encode(&even)
			encoded := time.Now()
			if err != nil {
				frame.Release()
				fail(err.Error())
				return
			}
			// Here a call would send pkt.Data, and the other side
			// would decode it.
			out, err := dec.Decode(pkt)
			if err != nil {
				frame.Release()
				fail(err.Error())
				return
			}
			encode += encoded.Sub(start)
			decode += time.Since(encoded)
			bytes += len(pkt.Data)
			if pkt.Key {
				st.keys++
			}
			frame.Release()
			shown = out
		}
		if shown != nil {
			// A captured frame that is shown as it is, and is in GPU
			// memory, is drawn from there.
			if err := p.video.Take(shown); err != nil {
				fail(err.Error())
			}
		}
		frames++
		if d := time.Since(since); d >= 500*time.Millisecond {
			st.encoder, st.width, st.height = name, width, height
			st.direct = p.video.Direct()
			if enc == nil {
				st.encoder = ""
			}
			st.frames = float64(frames) / d.Seconds()
			st.bits = float64(8*bytes) / d.Seconds()
			st.encode, st.decode = encode/time.Duration(frames), decode/time.Duration(frames)
			report(st)
			frames, bytes, encode, decode, since = 0, 0, 0, 0, time.Now()
		}
	}
}
