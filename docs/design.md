# ggvd design

ggvd captures screens and encodes and decodes video in real time for ggui
apps, without cgo. Its first user is a Discord client that shares a screen
and, later, makes video calls. This document surveys the ways to do each
part on each system, says which were chosen and why, and separates what
was run from what was only read.

## What a call needs

- A packet for each frame at once: no look-ahead, no B-frames, nothing
  held back in the encoder or the decoder.
- The bitrate changes while the stream runs, as the network does.
- A key frame when the far end asks for one, and otherwise as few as
  possible.
- H.264 first. Every Discord client and every browser decodes it, and
  every GPU of the last ten years encodes it.
- Packets in a form RTP payloaders take. Transport, signalling and
  encryption are the application's.
- No cgo. System libraries are loaded at run time through purego; wire
  protocols (Wayland, D-Bus) and system calls are written in Go.

## The machine things were run on

Everything marked "run" below was run on one laptop: an Intel Core
i5-1135G7 (4 cores, 8 threads) with Iris Xe graphics, NixOS, Linux 6.18,
Hyprland 0.57.2, PipeWire 1.6, Mesa 26.3, Go 1.27.4. It has no NVIDIA or
AMD GPU, and no macOS or Windows was at hand: what is said about those is
from documentation and source, and is marked so.

## Capture

### Linux

| Way | Works on | Picker | Verdict |
|---|---|---|---|
| xdg-desktop-portal ScreenCast + PipeWire | GNOME, KDE, wlroots, Hyprland, sandboxes | the system's | chosen, for applications |
| ext-image-copy-capture-v1 | wlroots 0.19+, Hyprland, niri, COSMIC | none | chosen, for tests and for apps that pick themselves |
| wlr-screencopy-unstable-v1 | older wlroots, Hyprland | none | not now: the protocol above replaces it |
| X11 (MIT-SHM, Composite, Damage) | X11 sessions | none | later |
| KMS (kmsgrab) | anything | none | no: needs CAP_SYS_ADMIN |

**The portal** is the only way that works everywhere on Wayland, and the
only one GNOME and KDE offer. The application asks over D-Bus
(`org.freedesktop.portal.ScreenCast`: CreateSession, SelectSources,
Start, OpenPipeWireRemote), the system shows its own picker, and the
frames come as a PipeWire stream, as DMA-BUFs or shared memory. A
restore token lets a later session skip the picker. The D-Bus side is
small and is written in Go on a Unix socket.

The PipeWire side is the hard part. Two ways:

- libpipewire through purego. `pw_stream` does the negotiation and the
  buffer exchange. Its parameters are SPA pods, which C builds with
  header-only macros: here they are written as bytes, by hand. Its
  callbacks run on the thread that iterates the loop, so the loop is
  iterated on a locked goroutine and no foreign thread calls into Go.
- The native protocol in Go. A consumer has to be a client node: shared
  memory activation records, eventfds, the whole of what `pw_stream`
  hides. Possible, as ggau did for PulseAudio, but several times the
  work, and the protocol is not a stable interface.

libpipewire through purego is chosen. A system with PipeWire has the
library.

**ext-image-copy-capture-v1**, with ext-image-capture-source-v1, is the
standard Wayland protocol for the same thing without a portal: the client
names an output or a window, offers a buffer, and the compositor copies
into it and says what changed. It needs nothing but the Wayland socket,
so it is written in Go on the wire, and it shows no dialog, so a test can
run it on a headless output without a person. Run: Hyprland 0.57.2 lists
`ext_image_copy_capture_manager_v1`, the output and toplevel source
managers, and `zwlr_screencopy_manager_v1`. GNOME and KDE do not have it.

An application that wants the user's consent and every desktop takes the
portal. One that draws its own picker on a compositor that allows it, or
a test, takes the Wayland protocol.

### macOS (not run)

ScreenCaptureKit (macOS 12.3+): `SCStream` with an `SCContentFilter` of a
display or a window delivers `CMSampleBuffer`s backed by IOSurfaces,
which VideoToolbox encodes without a copy. `SCContentSharingPicker`
(macOS 14) is the system's picker. It is Objective-C with delegates and
blocks on dispatch queues, which purego's objc package can make; the
callbacks come from threads Go did not start, which purego supports on
darwin. The older `CGDisplayStream` is deprecated and outputs only
displays. The user grants Screen Recording once, in System Settings.

### Windows (not run)

- Windows.Graphics.Capture (Windows 10 1803; without its picker from
  1903): monitors and windows, as Direct3D 11 textures from a frame pool
  that can be free-threaded, with the cursor and a border the system
  draws. WinRT, so COM through `syscall`.
- DXGI Desktop Duplication (Windows 8): monitors only, plain COM, dirty
  and move rectangles, no border.

Windows.Graphics.Capture is the one to build first, since a call shares
windows as often as monitors; Desktop Duplication is the fallback for a
monitor.

## Encoding

| Way | Where | Run here | Verdict |
|---|---|---|---|
| VA-API | Linux: Intel, AMD | yes, Intel | chosen: the hardware encoder on Linux |
| OpenH264 | everywhere | yes | chosen: the software encoder, everywhere |
| Vulkan Video | Linux, Windows: AMD, NVIDIA | no encode on Intel | later |
| NVENC | NVIDIA | no | later |
| V4L2 stateful | ARM boards | no | later |
| VideoToolbox | macOS | no | the encoder on macOS |
| Media Foundation | Windows | no | the encoder on Windows |
| libx264 | everywhere | as a yardstick | no: GPL |
| libavcodec | everywhere | as a yardstick | no: see below |
| go.264 | pure Go | yes | no for encoding: see below |

**VA-API.** libva is a thin C API, easy to call through purego. The
application writes the parameter sets and slice headers itself and the
driver codes the macroblocks; the driver also does rate control, and
takes a new bitrate with any frame. A key frame is a frame submitted as
IDR. Low power encoding (VDEnc) on Intel is one entry point. Run: with
Intel's iHD driver 26.3.5, `vainfo` lists `VAEntrypointEncSlice` and
`VAEntrypointEncSliceLP` for Constrained Baseline, Main and High, and
ffmpeg and go.264 both encode 1080p through it at about 5 ms a frame.
The system this ran on does not install the driver: it was taken from
nixpkgs and named with `LIBVA_DRIVERS_PATH`, which the dev shell of this
repository does too. AMD (Mesa's radeonsi) was not run.

**Vulkan Video** would give one encoder for every vendor, and share a
device with ggfx. But Mesa's Intel driver has no encode: run, ffmpeg's
`h264_vulkan` answers "Device does not support the
VK_KHR_video_encode_queue extension" on this machine. AMD (RADV) and
NVIDIA have it. It is the way to NVIDIA without NVENC's own API, and is
worth doing after VA-API.

**NVENC** is NVIDIA's own library (`libnvidia-encode.so`), with large
versioned structures; **V4L2** stateful encoders are what Raspberry Pi
and Rockchip boards have, driven by ioctls alone. Neither could be run
here.

**VideoToolbox** (not run) fits the interface as it is:
`VTCompressionSession` with `RealTime`, `AllowFrameReordering` off,
`AverageBitRate` set while it runs, and `ForceKeyFrame` given with a
frame. It is a C API.

**Media Foundation** (not run): the H.264 encoder transforms take
`CODECAPI_AVLowLatencyMode`, `CODECAPI_AVEncCommonMeanBitRate` while they
run and `CODECAPI_AVEncVideoForceKeyFrame`. Hardware transforms are
asynchronous. COM through `syscall`.

**OpenH264** is Cisco's encoder and decoder for calls, BSD licensed: no
B-frames, bitrate and frame rate by option while it runs, a key frame on
request, a mode for screen content. It is one small library with a C
interface (a table of functions), the same on Linux, macOS and Windows,
and Cisco publishes binaries. Run, version 2.7.0, 1920x1080 at 30 frames a
second, pictures of ggvdtest (a desktop with text that scrolls) unless
noted:

| Setting | A frame takes (median / 95%) | CPU a frame | Bits | PSNR |
|---|---|---|---|---|
| camera mode, 4 threads | 13.3 / 18.5 ms | 38 ms | 3895 kbit/s | 36.5 dB |
| screen mode, 4 threads | 34.7 / 39.8 ms | 60 ms | 1633 kbit/s | 36.5 dB |
| screen mode, High profile | 35.1 / 40.5 ms | 61 ms | 1372 kbit/s | 36.5 dB |
| camera mode, 60 fps | 12.8 / 16.1 ms | 37 ms | 5854 kbit/s | |
| camera mode, ffmpeg's testsrc2, I420 in | 8.6 / 10.8 ms | 17 ms | 3986 kbit/s | |
| 1280x720, screen mode, 1 thread | 23.0 / 25.2 ms | 27 ms | 628 kbit/s | |
| 1280x720, camera mode, 1 thread | 11.1 / 12.7 ms | 15 ms | 2504 kbit/s | |

The times include converting the frame from BGRX to I420 (1.7 ms at
1080p). Screen mode finds what scrolled, and codes the same picture in
well under half the bits, but takes longer than a frame lasts at 1080p
on this processor; so the encoder uses it up to 720p at 30 frames a
second and camera mode above. The decoder takes 2.8 ms for a 1080p frame.

**libx264** is faster and better (below), and GPL, which an MIT library
cannot ask its users to accept. It serves here as the yardstick.

**libavcodec** has every encoder above behind one API. It is not used
because its structures change layout with every major version and are
read and written by field, which purego can only do by offsets kept for
each version; because distributions build it under different licences;
and because its VA-API encoder cannot change bitrate while it runs.

**go.264** (github.com/oops1/go.264) claims H.264 encoding and decoding
in pure Go with hardware engines and no cgo. Read and run, at commit
cc9c9d0 (v1.9.0, 2026-11-11):

- Licence BSD 2-Clause. 74,000 lines of Go, 148 commits between
  2026-08-30 and 2026-11-11, all but two by one author. It has a
  conformance corpus checked against ffmpeg, and fuzz corpora.
- Its software decoder decoded a 1080p High profile stream from libx264
  to the same bytes as ffmpeg, at 21 ms a frame on one thread.
- Its software encoder is as good as x264's fastest presets (40.1 dB at
  4284 kbit/s on testsrc2, where x264 superfast gives 40.2 dB at 4150),
  but takes 51 ms a frame at 1080p on all eight threads (257 ms of CPU):
  20 frames a second at best.
- Its VA-API path did run here, at 5.3 ms a frame, but codes at a fixed
  quantiser and ignores the bitrate. Its NVENC and Media Foundation
  paths could not be run here.
- The bitrate cannot be changed while an encoder runs. A key frame can
  be forced on the software and VA-API paths only.

So it is not relied on for encoding: too slow in software, and no rate
control where it is fast. Its decoder is the interesting part: a decoder
with nothing to install. It is kept in mind as a fallback for a system
without OpenH264, and is not a dependency now.

For comparison, libx264 through ffmpeg with `-tune zerolatency`, on the
same pictures of ggvdtest:

| Preset | Time a frame, 4 threads | Bits | PSNR |
|---|---|---|---|
| ultrafast | 2.4 ms | 1405 kbit/s | 27.6 dB |
| ultrafast | 2.5 ms | 3136 kbit/s | 38.1 dB |
| superfast | 3.5 ms | 3060 kbit/s | 38.3 dB |
| veryfast | 5.5 ms | 2550 kbit/s | 41.6 dB |

## Decoding

OpenH264 decodes Constrained Baseline, Main and High without interlace,
which is what calls send, in 2.8 ms for a 1080p frame (run). It is the
decoder everywhere to begin with.

Hardware decoding on Linux (VA-API, or Vulkan Video, which Mesa's Intel
driver does have for decoding) needs the slice headers parsed and the
reference pictures kept by the caller. That is a known amount of Go, and
comes after the rest: software decoding of one 1080p stream costs a tenth
of one core. VideoToolbox (`VTDecompressionSession`) and Media Foundation
take whole access units and need no parsing.

## The interfaces

In the root package, and nothing there depends on a system:

- `Frame`: a picture in CPU memory (`Planes`), in GPU memory (`DMABuf`),
  or both; lent by what made it and given back with `Release`.
- `Source`: `ReadFrame` waits for the next frame. A screen has a frame
  when it changes.
- `Encoder`: `Encode` takes a frame and returns its packet at once;
  `SetBitrate` and `ForceKeyFrame` may be called from any goroutine.
- `Decoder`: `Decode` takes a packet and lends a frame;
  `ErrKeyFrameNeeded` says that the application is to ask for a key
  frame.
- `Packet`: one access unit in Annex B form with its time, which is what
  pion's H.264 payloader and others take.

Each backend is a package: `openh264`, and the ones to come. They return
errors that wrap `ErrUnavailable` when the machine lacks what they need,
so an application tries one after another.

GPU memory is in the interface from the start, though the first paths
copy: capture gives DMA-BUFs, VA-API takes them, and ggfx shows them
(`NewExternalDMABufImage`), so a frame can go from the compositor to the
encoder and to the window without touching the processor. On macOS the
same role is an IOSurface and on Windows a Direct3D texture; `Frame` will
grow a field for each when those backends are written.

## What is and is not tested

Run on the machine above: the root package, `openh264` (encode, decode,
bitrate change, forced key frames, loss), the measurements in this
document. Everything else in this document is a plan or a reading of
documentation, and the sections say which.
