// Command viewer shows what a video call does to a picture: it takes
// frames from a source, encodes them as H.264, decodes them again and
// shows the result, with what it cost.
//
//	go run ./examples/viewer
//	go run ./examples/viewer -encoder openh264 -size 1920x1080
//	go run ./examples/viewer -output DP-1
//	go run ./examples/viewer -pick
//
// The source is a test picture unless -output or the list in the window
// names an output of the Wayland compositor or a screen or a window of
// macOS or Windows to capture, or -pick or the
// list asks the desktop for its dialog, in which the user picks a screen
// or a window. It shows what an
// application adds to the packages: a goroutine that moves frames, and a
// videoview.Video that they are shown on.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"time"

	"github.com/ironpark/ggui"
	"github.com/ironpark/ggui/ui"
	"github.com/ironpark/ggui/widget"

	"github.com/ggstaxx/ggvd/videoview"
	"github.com/ggstaxx/ggvd/wlcapture"
)

// The names of the sources that are not outputs: the test picture, and
// whatever the user picks in the dialog of the desktop.
const (
	pattern = "Test picture"
	picker  = "Pick a screen or a window"
)

func main() {
	var s settings
	output := flag.String("output", "", "an output of the compositor, or a screen or window as the list in the window names it, to capture in place of the test picture")
	flag.StringVar(&s.encoder, "encoder", "auto", "vaapi, videotoolbox, openh264, auto for the first that there is, or none to show the frames as they are")
	pick := flag.Bool("pick", false, "capture what is picked in the dialog of the desktop, in place of the test picture")
	size := flag.String("size", "1280x720", "the size of the test picture")
	flag.IntVar(&s.frameRate, "fps", 30, "the frames a second of the test picture, and what the encoder is told")
	bitrate := flag.Int("bitrate", 3000, "kbit/s")
	exit := flag.Duration("exit", 0, "leave after this long, with the numbers printed: for a test")
	flag.Parse()
	if _, err := fmt.Sscanf(*size, "%dx%d", &s.width, &s.height); err != nil || s.width < 16 || s.height < 16 {
		log.Fatalf("a size of %q", *size)
	}
	s.width, s.height = s.width&^1, s.height&^1

	sources := []string{pattern, picker}
	if outputs, err := wlcapture.Outputs(); err == nil {
		for _, o := range outputs {
			sources = append(sources, o.Name)
		}
	}
	names, open := system()
	sources = append(sources, names...)
	s.system = open
	source := pattern
	if *output != "" {
		source = *output
	}
	if *pick {
		source = picker
	}

	v := &viewer{
		settings: s,
		video:    videoview.New(),
		sources:  sources,
		source:   ggui.State(source),
		bitrate:  ggui.State(float64(*bitrate)),
		stats:    ggui.State(stats{}),
		message:  ggui.State(""),
	}
	var app *ggui.App
	app = ggui.NewApp(ggui.AppConfig{
		ID:        "dev.ggvd.viewer",
		Title:     "ggvd",
		Width:     960,
		Height:    680,
		Resizable: true,
	}, func(b ggui.Build) ggui.Widget {
		if *exit > 0 {
			port := b.Port()
			time.AfterFunc(*exit, func() {
				port.Post(func(u ggui.UI) {
					fmt.Println(u.Peek(v.stats).line())
					if m := u.Peek(v.message); m != "" {
						fmt.Println(m)
					}
					app.Quit()
				})
			})
		}
		return v.build(b)
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

type viewer struct {
	settings
	video   *videoview.Video
	sources []string

	source  *ggui.StateValue[string]
	bitrate *ggui.StateValue[float64]
	stats   *ggui.StateValue[stats]
	message *ggui.StateValue[string]

	// pipe is what runs now. It is the UI goroutine's.
	pipe *pipeline
}

func (v *viewer) build(b ggui.Build) ggui.Widget {
	port := b.Port()
	// Another source has a pipeline of its own.
	b.Watch(v.source, func(u ggui.UI, source string) ggui.Cleanup {
		ctx, cancel := context.WithCancel(context.Background())
		s := v.settings
		s.source, s.bitrate = source, int(u.Peek(v.bitrate))*1000
		p := newPipeline(s, v.video)
		v.pipe = p
		u.Set(v.message, "")
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(ctx, func(st stats) {
				port.Post(func(u ggui.UI) { u.Set(v.stats, st) })
			}, func(message string) {
				port.Post(func(u ggui.UI) { u.Set(v.message, message) })
			})
		}()
		return func() {
			cancel()
			<-done
		}
	})
	b.Watch(v.bitrate, func(u ggui.UI, kbit float64) ggui.Cleanup {
		if v.pipe != nil {
			v.pipe.setBitrate(int(kbit) * 1000)
		}
		return nil
	})

	key := func(ggui.UI) {
		if v.pipe != nil {
			v.pipe.forceKey()
		}
	}
	return widget.Column(
		widget.Box(widget.Row(
			ui.Select(v.source).Options(v.sources).Name("Source"),
			widget.Expanded(ui.Slider(v.bitrate, 200, 12000).Step(100).Name("Bitrate")),
			widget.TextOf(ggui.Map(v.bitrate, func(kbit float64) string { return fmt.Sprintf("%5.0f kbit/s", kbit) })),
			ui.Button("Key frame", key),
		).Space(3).Align(widget.AlignCenter)).Pad(8, 12),
		ui.Divider(),
		widget.Expanded(widget.Center(v.video.View(videoview.Options{Alt: "The decoded video"}))),
		ui.Divider(),
		widget.Box(widget.Column(
			widget.TextOf(ggui.Map(v.stats, stats.line)),
			widget.TextOf(v.message),
		).Space(1)).Pad(8, 12),
	).Stretch()
}
