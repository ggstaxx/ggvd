# ggvd

Screen capture and real-time video encoding and decoding for
[ggui](https://github.com/ironpark/ggui) apps, without cgo. The video
counterpart of [ggau](https://github.com/ggstaxx/ggau).

ggvd is made for calls and screen sharing: a packet for each frame at
once, no B-frames, a bitrate that changes while the stream runs, and a key
frame on request. The network is the application's.

ggvd is new, and its API will change. Linux is what was made on a real
machine; macOS and Windows were made in the virtual machines of GitHub,
and their tests have passed once on a real Mac and a real PC. See
[what runs where](#what-runs-where).

```go
// Linux. On macOS it is sckit.Open, on Windows wgc.Open.
source, err := wlcapture.Open(wlcapture.Options{Output: "DP-1"})

// The GPU through VA-API or VideoToolbox, or else the processor through
// OpenH264.
enc, err := auto.NewEncoder(ggvd.EncoderConfig{
	Width: 1920, Height: 1080, FrameRate: 30, Bitrate: 4_000_000,
})

for {
	frame, err := source.ReadFrame(ctx)
	packet, err := enc.Encode(frame)
	frame.Release()
	send(packet.Data, packet.PTS, packet.Key) // H.264, Annex B
}

enc.SetBitrate(1_500_000) // the network got worse
enc.ForceKeyFrame()       // the far end lost a packet
```

And on the other side, in a ggui window:

```go
video := videoview.New()
go func() {
	for packet := range received {
		frame, err := dec.Decode(packet)
		if errors.Is(err, ggvd.ErrKeyFrameNeeded) {
			askForKeyFrame()
			continue
		}
		video.Show(frame)
		frame.Release()
	}
}()
return video.View(videoview.Options{Alt: "Screen of Ada"})
```

| Package | |
|---|---|
| `ggvd` | frames, pixel format conversion, and the Source, Encoder and Decoder interfaces |
| `wlcapture` | captures an output or a window of a Wayland compositor (ext-image-copy-capture) |
| `portal` | captures what the user picks in the dialog of the desktop (ScreenCast portal, PipeWire) |
| `sckit` | captures a display or a window of macOS (ScreenCaptureKit) |
| `wgc` | captures a display or a window of Windows (Windows Graphics Capture) |
| `vaapi` | H.264 encoder and decoder on the GPU, with VA-API |
| `videotoolbox` | H.264 encoder and decoder of macOS, with VideoToolbox |
| `openh264` | H.264 encoder and decoder on the processor, with libopenh264 |
| `vpx` | VP8 and VP9 decoder on the processor, with libvpx |
| `demux` | The packets of video files: MP4, MOV, Matroska and WebM |
| `auto` | the encoder and decoder the machine has: the GPU, or else the processor |
| `h264` | walks the NAL units of a packet, for an RTP payloader |
| `videoview` | a ggui widget that shows frames |
| `ggvdtest` | test pictures, a source of them, PSNR |

System libraries are loaded at run time through
[purego](https://github.com/ebitengine/purego). None is needed to build,
and a package whose library is missing says so with an error that wraps
`ggvd.ErrUnavailable`.

The design, the survey of the ways to capture and encode on each system,
and the measurements are in [docs/design.md](docs/design.md).

## What runs where

| | Linux | macOS | Windows |
|---|---|---|---|
| Capture | `wlcapture`, run on Hyprland; Sway and other wlroots compositors, niri and COSMIC have its protocol and were not run. `portal`, run with the real portal of Hyprland, a script in place of its dialog; GNOME and KDE have the portal and were not run | `sckit`, run in a virtual machine | `wgc`, run in a virtual machine |
| Encode and decode on the GPU | `vaapi`: Intel, run; AMD, not run | `videotoolbox`, run in a virtual machine | not written |
| Encode and decode on the processor | `openh264`, run | `openh264`, run in a virtual machine | `openh264`, run in a virtual machine |
| Show | `videoview`, run | `videoview`, never run | `videoview`, never run |

"Run in a virtual machine" is run by the tests on the machines that
GitHub gives to them, with real pixels: a window that the tests show,
captured, encoded, decoded and compared. Those machines have one small
display, nobody to answer a dialog, and on Windows no GPU. The tests
have also passed on one real Mac (Apple silicon, three displays, one of
them 5K Retina) and one PC with Windows 11, as
[docs/real-machines.md](docs/real-machines.md) tells, with what is
still open there: the permission dialog, HDR, the viewer, the numbers
of the real encoders, and more, each with its command.
"Never run" is code that builds for the system and was not run on it:
the widget, and so the viewer, on macOS and Windows. Windows has no
encoder of the GPU yet, and OpenH264 encodes there.

At 1920x1080 and 30 frames a second on a laptop of 2020 (Intel Core
i5-1135G7), `vaapi` takes 5 ms a frame and 4% of one core, and
`openh264` takes 13 ms and more than a whole core. OpenH264 is the
fallback, and a good one up to 1280x720. With `wlcapture.Options.DMABuf`
the captured frames stay in GPU memory and `vaapi` encodes them without
a copy; that needs libgbm. `portal.Options.DMABuf` does the same with
what the user picked, where the desktop gives DMA-BUFs (Hyprland does).

Decoding a 1280x720 stream at 30 frames a second takes `vaapi` 4% of one
core and `openh264` 24%; nine at once take 22% and more than a whole
core. With `DecoderOptions.DMABuf` the decoded frames are DMA-BUFs that
`videoview.Video.Take` draws without a copy, and nine streams take 9%.
The GPU decoder does not decode B frames, interlace or slice groups,
which calls do not send: `auto.NewDecoder` goes on with OpenH264 when a
stream has them.

`portal` needs xdg-desktop-portal and libpipewire-0.3, which a desktop
with PipeWire has. `vaapi` needs libva and the driver of the GPU: `intel-media-driver` for
Intel, Mesa for AMD. `vainfo` lists `VAEntrypointEncSlice` for H.264 when
encoding will work, and `VAEntrypointVLD` when decoding will.

## The viewer

```sh
go run ./examples/viewer
go run ./examples/viewer -encoder openh264 -size 1920x1080
```

It encodes a test picture, or an output chosen in its window, decodes it
again, and shows the result with what it cost.

```sh
go run -tags zzfx ./examples/viewer -encoder none -output NAME
```

shows an output as it is captured, drawn from GPU memory without a copy:
`videoview.Video.Take` does that when ggfx runs its Vulkan driver, which
the tag builds in.

## Development

`nix develop` gives Go, the tools, ffmpeg, and the libraries on the
library path. `nix develop .#intel` also names Intel's VA-API driver, for
a system that has none installed. `nix flake check` builds and tests.

```sh
go test ./...
```

Tests of a backend skip when the machine lacks what it needs:

- `GGVD_OPENH264_LIBRARY` names the OpenH264 library when it is not where
  the system looks for libraries.
- The capture tests need an output they may draw on.
  `GGVD_TEST_HYPRLAND=1` has them make a headless output in the Hyprland
  they run in, and take it away after; `GGVD_TEST_OUTPUT` names an output
  that is there. They never capture an output they were not given.
- On macOS the capture tests need the window that they capture, a
  program built from `sckit/testdata/window.m` and named by
  `GGVD_TEST_MAC_WINDOW`, and a terminal that is allowed to record the
  screen; on Windows they show their window themselves.
  [docs/real-machines.md](docs/real-machines.md) has the commands.

## License

[MIT](./LICENSE)
