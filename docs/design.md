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
AMD GPU. No Mac and no Windows PC was at hand: what is marked "run in a
virtual machine" was run by the tests on the machines that GitHub gives
to them (macOS 26 on Apple silicon; Windows Server 2025 without a GPU),
and [real-machines.md](real-machines.md) lists what only a real one can
show.

## Capture

### Linux

| Way | Works on | Picker | Verdict |
|---|---|---|---|
| xdg-desktop-portal ScreenCast + PipeWire | GNOME, KDE, wlroots, Hyprland, sandboxes | the system's | chosen, where the user picks |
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

Package `wlcapture` is this one, and is what runs today. It captures
into shared memory buffers, up to four of them so that a frame can be
held while the next is taken, and asks for the whole picture each time.
Run on Hyprland: a headless output with a surface of known pictures is
captured to the pixel, and at 30 pictures a second none is torn. Two
things about Hyprland showed: a capture of a still screen waits for the
next change, which is what `ReadFrame` wants, and a new surface is faded
in over most of a second, so the first frames of a capture are not yet
the picture. Capturing a window was run once by hand, on the window of
the viewer example, and has no test.

With `Options.DMABuf` the buffers are in GPU memory instead: made with
libgbm on the device the compositor names, linear, handed over through
`zwp_linux_dmabuf_v1`, and mapped so that they can be read here too. A
frame then has both its DMA-BUF and its pixels. Run on Hyprland with
Intel graphics, where the pixels read back are those drawn. Only linear
buffers are asked for, which every device can make and read; a
compositor that takes none, or a system without libgbm, gives frames in
shared memory as before. Reading mapped GPU memory is quick on
integrated graphics and can be slow on a card of its own, so the option
is for a consumer that takes the DMA-BUF.

Package `portal` is the portal backend: the D-Bus side with
github.com/godbus/dbus, which is pure Go, and libpipewire through purego,
on a goroutine locked to its thread that iterates the loop itself. It
asks for raw video in BGRx, BGRA, RGBx or RGBA, in memory it can map
(or in GPU memory, below), copies each buffer to a frame, and drops a
frame nobody read when the
next comes. A restore token is kept for the next time. Run, in parts:

- The PipeWire side, against a node of GStreamer test pictures on the
  PipeWire of the session: frames of the size and rate that were sent,
  the four formats with the right colours, times from the header of the
  stream.
- The D-Bus side, against a fake portal on a bus of the test: the
  calls, their options, a refusal by the user, a bus without a portal;
  and the two together, the fake portal handing out a connection to
  PipeWire and the test node.
- The parameters are the bytes that the macros of PipeWire build,
  compared in a test.

And the whole against the real portal, on Hyprland (xdg-desktop-portal
1.22.1 with xdg-desktop-portal-hyprland 1.5.0), in a test that needs no
person, `TestPortalOfHyprland`. It runs the two programs on a session
bus of its own that starts no services, with configuration, data and
runtime directories of its own, so the portal of the desktop is not
touched; and the backend is configured to run a script in place of its
dialog, which names a headless output that the test makes, draws on and
takes away. Nothing else can be picked. With pictures changing 30 times
a second on that output:

- the first frame is the picture that stood on the output, so the
  stream of this backend does not begin with black or empty frames;
- 120 frames came in 4.0 s, each one of the drawn pictures to the
  pixel, in order, every time after the one before, 118 to 120
  different pictures of them;
- Close ends a read that waits;
- an Open with the restore token gives the output again without the
  picker running, and a new token;
- a picker that names nothing is `ErrCancelled`;
- the same again with frames in GPU memory.

`GGVD_TEST_HYPRLAND=1 go test ./portal` runs it in the development shell
of the flake, which says where the two programs are. The dialog itself,
with a person choosing, is `TestRealPortal` (`GGVD_TEST_PORTAL=1`), and
was not run by a person yet; neither were the portals of GNOME and KDE.

With `portal.Options.DMABuf` the frames are DMA-BUFs (run, in the same
test): the buffer of the desktop itself, with the linear modifier,
mapped so that it can still be read. Nothing is copied. A frame keeps
its buffer until it is released, and the desktop goes on with the
others: Hyprland's portal gave four, and a reader that kept one frame
while it read the next still got every picture. Given to the VA-API
encoder without their pixels in CPU memory, the frames came out 41.3 dB
from what was drawn, the worst 36.3 dB: a screen share that copies
nothing between the compositor and the encoder. When the output took
another size while a frame was kept, the kept frame stayed as it was,
one more frame of the old size came, and then frames of the new size.

How the stream asks matters more than it should. PipeWire has a stream
offer both kinds of memory, and the two sides settle on the first that
fits. Run, that is not what happens:

- offered GPU memory and mapped memory, in either order, the portal of
  Hyprland gave mapped memory, which it reads back from the GPU and
  warns about;
- offered GPU memory alone it gave DMA-BUFs;
- offered GPU memory alone, a node that has none (GStreamer's
  pipewiresink) fails, and so does its own stream: the source of the
  video stops for good, which no fallback after the fact repairs.

So the stream first asks the node what it offers (the registry, a proxy
of the node, its EnumFormat parameters), and then offers GPU memory
alone if the node has it with the linear modifier, and mapped memory
alone if not. Other modifiers are not asked for: a window draws linear
memory, an encoder takes it, and it can be mapped.

The cursor as metadata is not taken: it is drawn into the frames.

A frame's time is that of the header of its buffer, counted from the
first frame, for as long as the headers have times that go forward, and
the clock's otherwise: GStreamer sends zero with its first buffer, which
used to put the first frame after the second.

An application that wants the user's consent and every desktop takes the
portal. One that draws its own picker on a compositor that allows it, or
a test, takes the Wayland protocol.

### macOS (run in a virtual machine)

`sckit` is ScreenCaptureKit (macOS 12.3+): an `SCStream` with an
`SCContentFilter` of a display or of one window delivers
`CMSampleBuffer`s backed by IOSurfaces. It is Objective-C with a
delegate class, blocks and a dispatch queue, all made through purego's
objc package; the callbacks come on threads that Go did not start. The
older `CGDisplayStream` is deprecated and gives displays alone.
`SCContentSharingPicker` (macOS 14), the picker of the system, is not
used: `sckit.Displays` and `sckit.Windows` list what there is, and the
application shows the list.

A frame is BGRX in sRGB, its planes the memory of the IOSurface, locked
for reading until the frame is released, and `Frame.CVPixelBuffer` is
the buffer itself, which `videotoolbox` encodes without a copy. A frame
of a window is cut to the window, and when the window takes another
size the stream is told the new size, so that the frames follow it
after one frame of the old size at most. The pointer is drawn in or left
out by an option. A user who has not allowed the program to record the
screen gets `sckit.ErrPermission` from `Open`; `sckit.Allowed` tells
without asking, and `sckit.Request` has macOS ask.

Run on the Macs that GitHub gives to tests (macOS 26 on Apple silicon,
virtual, one display of 1024x768 at one pixel a point, allowed to record
the screen beforehand), by tests that show a window of their own whose
color changes five times a second: the display at 60 frames a second
with every color of the window in its order, the window alone, its
growing and shrinking, the pointer in and out, frames kept while others
are read, and the end of a read by `Close`. The error of a user who said
no was only made by hand, as ScreenCaptureKit makes it: the dialog, a
Retina display, several displays and HDR need a real Mac, and
[real-machines.md](real-machines.md) says what to run on one.

### Windows (run in a virtual machine)

There are two ways:

- Windows.Graphics.Capture (Windows 10 1803; without its picker from
  1903): displays and windows, as Direct3D 11 textures from a frame pool
  that can be asked from any thread, with the pointer drawn in or not
  (Windows 10 2004) and a yellow border that the system draws and lets a
  program switch off from Windows 11. An interface of the Windows
  Runtime, so COM through `syscall`.
- DXGI Desktop Duplication (Windows 8): displays only, plain COM, with
  the rectangles that changed, no border, and the pointer as a shape of
  its own that the program has to draw.

`wgc` is the first, since a call shares a window as often as a screen,
and one way then does both: a window that follows its size, is captured
though others cover it, and ends with an error when it is closed.
Desktop Duplication would add nothing but Windows 8 and a display
without a border on Windows 10, and it has to be set up again whenever
the display changes its mode; it is not written. Both ran on the
machines of GitHub (see the branch `probe/runners`), as did GDI.

`wgc` calls the interfaces by their tables of functions, and makes no
object of COM itself: it asks the pool for a frame every 4 ms where the
system would call an event handler. A frame of the system is a texture
of the GPU; `wgc` copies it to one that the processor reads and gives
that memory as a BGRX frame, of the part that the content fills. Up to
four frames are lent at a time. The system gives a frame when the
picture changes, and none for a screen that stands still. Windows
captures the windows of programs: one inside another or a tool window
is refused. The frames stay on the processor because the encoder there
is OpenH264; a texture in `Frame` is for the day there is an encoder of
the GPU.

Run on the Windows machines of GitHub (Windows Server 2025, no GPU, so
Direct3D on the processor, one display of 1024x768), by tests that show
a window of their own whose color changes five times a second: the
display, the window alone with every color in its order, its growing
and shrinking, the pointer in and out (103 pixels of it), frames kept,
`Close`, the end when the window is closed, and each frame encoded and
decoded by OpenH264 with the color it had. Nobody is asked: Windows has
no dialog for this. A real GPU, several displays, display scaling, HDR
and the border need a real PC: [real-machines.md](real-machines.md).

## Encoding

| Way | Where | Run here | Verdict |
|---|---|---|---|
| VA-API | Linux: Intel, AMD | yes, Intel | chosen: the hardware encoder on Linux |
| OpenH264 | everywhere | yes | chosen: the software encoder, everywhere |
| Vulkan Video | Linux, Windows: AMD, NVIDIA | no encode on Intel | later |
| NVENC | NVIDIA | no | later |
| V4L2 stateful | ARM boards | no | later |
| VideoToolbox | macOS | in a virtual machine | chosen: the encoder and decoder on macOS |
| Media Foundation | Windows | its software encoder, in a probe | later: the encoder of the GPU on Windows |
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
nixpkgs and named with `LIBVA_DRIVERS_PATH`, as `nix develop .#intel`
does. AMD (Mesa's radeonsi) was not run.

Package `vaapi` is that encoder. What it does, and why:

- It takes the entry point that holds a bitrate. On this machine the low
  power one offers a fixed quantiser alone, because the firmware it
  needs (HuC) is not loaded, so the full one (`EncSlice`) is used, with
  constant bitrate and a buffer of one second.
- It writes the sequence and picture parameter sets itself and hands
  them to the driver as packed headers, so that the stream says what
  ggvd means: BT.709 in video range, one reference and no reordering
  (`max_num_reorder_frames` 0, which lets a decoder show each picture at
  once), picture order type 2. The slice headers are the driver's.
- One reference picture, two surfaces that take turns, no B-frames. A
  key frame is an IDR picture with the parameter sets before it.
- A new bitrate goes to the driver with the next frame, as sequence,
  rate control and buffer parameters.
- A frame of red, green and blue is copied to a surface as it is, and
  the video processor of the GPU (`VAEntrypointVideoProc`) converts it
  into the NV12 surface that is encoded: BT.709 in video range, as the
  stream says. A device without a video processor, a frame that is
  already YUV, and `ConvertOnCPU` take the conversion of the root
  package instead.
- A frame with a DMA-BUF of red, green and blue in one plane is not
  copied: the buffer becomes a surface (`VA_SURFACE_ATTRIB_MEM_TYPE_DRM_PRIME_2`),
  kept for as long as the buffer comes again, and the video processor
  reads it. Such a frame needs no pixels in CPU memory. A device that
  refuses the buffer has the frame copied from then on. Run with the
  buffers of `wlcapture` on one Intel GPU: capture and encoder on two
  GPUs, and buffers that are not linear, were not run.

Run, 1920x1080, High profile, frames of BGRX with the pictures of
ggvdtest unless noted:

| Setting | A frame takes (median / 95%) | CPU a frame | Bits | PSNR |
|---|---|---|---|---|
| 30 fps, 4 Mbit/s | 5.0 / 5.8 ms | 1.3 ms | 3915 kbit/s | 46.0 dB |
| the same, converted on the processor | 5.9 / 7.2 ms | 11.7 ms | 3908 kbit/s | 47.2 dB |
| the same, Constrained Baseline | 5.0 / 5.8 ms | 1.3 ms | 3910 kbit/s | 43.8 dB |
| 30 fps, 1.6 Mbit/s | 5.1 / 5.8 ms | 1.3 ms | 1562 kbit/s | 32.0 dB |
| 60 fps, 6 Mbit/s | 5.0 / 5.7 ms | 1.2 ms | 5858 kbit/s | |
| ffmpeg's testsrc2, I420 in, 4 Mbit/s | 4.7 / 5.0 ms | 1.9 ms | 4287 kbit/s | 41.0 dB |
| 1280x720, 2.5 Mbit/s | 2.8 / 3.3 ms | 0.8 ms | 2445 kbit/s | |

So an encoder at 1080p and 30 frames a second takes 4% of one core,
where converting on the processor took 35%. The picture the GPU
converts is 1.2 dB further from the reference, which is the conversion
of the root package: the two round differently. A wrong matrix or range
would cost far more, and a test holds the decoded picture to the frame
that went in.

From a DMA-BUF of `wlcapture`, the same encoder on a captured 1080p
output took 4.4 ms a frame where the copied frame took 5.0 ms, and
about half the processor time (0.8 ms against 1.4 to 1.7 ms, measured
over the whole process while the test also drew the screen, so
roughly). The copy was already small beside the encoding.

The bitrate is held closely: 1,999,998 bits a second for 2,000,000 asked
over three seconds, and 500,034 after `SetBitrate(500000)`. On testsrc2
ffmpeg's own `h264_vaapi` gives 41.0 dB at 4289 kbit/s, the same, and
x264 veryfast 40.8 dB at 4096. ffmpeg and OpenH264 decode the streams;
ffprobe reads High, level 4.0, no reordering, BT.709 in video range.

At a low bitrate the hardware is no better than x264's fast presets on
a screen that scrolls (32 dB at 1.6 Mbit/s, where OpenH264's screen mode
gives 42.6 dB): it does not look for what scrolled.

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

**VideoToolbox** fits the interface as it is: a `VTCompressionSession`
with `RealTime`, `AllowFrameReordering` off, `AverageBitRate` set while
it runs, and `ForceKeyFrame` given with a frame. It is a C API, called
through purego; its callback comes on a thread of the system.
`videotoolbox` asks for each frame to be finished before `Encode`
returns (`CompleteFrames`), so a packet belongs to the frame that was
given, and writes the packet as a byte stream with the parameter sets
before a key frame. A frame that has its `CVPixelBuffer`, as those of
`sckit` do, is encoded from it without a copy, BGRA as it is; others are
converted to NV12 into a buffer of the encoder. `EncoderOptions` choose
the profile, the processor or the hardware, the rate control that macOS
has for calls (`LowLatency`, from macOS 11.3, which may leave frames
out to hold the bitrate), and a limit of one and a half times the
bitrate in any second (`Limit`).

Run on the Macs of GitHub (Apple silicon, virtual: the encoder is
"paravirtualized ave.avc", which VideoToolbox calls hardware, and says
nothing of what the encoder of a real Mac does):

| 1280x720, 30 a second | Encode a frame | Decode a frame |
|---|---|---|
| hardware | 6 ms (the longest of 60: 30 to 60 ms, the first) | 2.5 ms |
| processor | 12 to 14 ms | 2 ms |
| low latency (`h264.rtvc`) | 8 to 9 ms | 2.5 ms |

Every frame had its packet when `Encode` returned, and every packet its
picture when `Decode` returned, in High, Main and Constrained Baseline.
The first frame of an encoder takes long: 270 to 380 ms when it was the
first frame of a captured display. The bitrate is followed within a
second: asked for 4000, 1500 and then 600 kbit/s, the hardware encoder
gave 4431, 3873, 4036, 3959, then 1462, 1531, 1524, 1496, then 612,
592, 606, 595 kbit/s in the seconds that followed, with no frame left
out, and the low latency one much the same; the encoder of the
processor fell too far at first when asked for 1500 (557, 744, 884,
922 kbit/s) and held 600. A picture that cannot be coded
at the bitrate at all, noise in every block, is coded far over it
(13 to 18 Mbit/s for 4) by the hardware and the processor encoders,
with or without `Limit`, since they leave no frame out; the low latency
one leaves out most frames instead (52 of 60). A forced key frame is
the next packet. A display of 1024x768 captured by `sckit` was encoded
from its buffers and decoded again with every color in its place.

The decoder asked for a key frame after a lost packet, started in the
middle of a stream at the next key frame, and gave 75 pictures and 2309
refusals for 2400 packets that were damaged, without a fault. On an
Intel Mac of GitHub an earlier probe found no hardware encoder, and the
encoder of the processor there refused Constrained Baseline and the low
latency rate control and gave its packets late: `videotoolbox` was not
run there, and what it does on an Intel Mac is not known.

**Media Foundation** (not written): the H.264 encoder transforms take
`CODECAPI_AVLowLatencyMode`, `CODECAPI_AVEncCommonMeanBitRate` while they
run and `CODECAPI_AVEncVideoForceKeyFrame`. Hardware transforms are
asynchronous. COM through `syscall`. A probe on the Windows machines of
GitHub found the software encoder and decoder of Microsoft and no
hardware transform, since those machines have no GPU: an encoder
written against them would be the software one, which is no better than
OpenH264 for a call, and the hardware ones, which are the reason to
write it, could not be run at all. So Windows encodes with OpenH264 for
now, and this waits for somebody with a real PC to run it on.

**OpenH264** is Cisco's encoder and decoder for calls, BSD licensed: no
B-frames, bitrate and frame rate by option while it runs, a key frame on
request, a mode for screen content. It is one small library with a C
interface (a table of functions), the same on Linux, macOS and Windows,
and Cisco publishes binaries. Run, version 2.7.0, 1920x1080 at 30 frames a
second, pictures of ggvdtest (a desktop with text that scrolls) unless
noted:

| Setting | A frame takes (median / 95%) | CPU a frame | Bits | PSNR |
|---|---|---|---|---|
| camera mode, 4 threads | 13.3 / 18.5 ms | 38 ms | 3895 kbit/s | 42.3 dB |
| screen mode, 4 threads | 34.7 / 39.8 ms | 60 ms | 1633 kbit/s | 42.6 dB |
| screen mode, High profile | 35.1 / 40.5 ms | 61 ms | 1372 kbit/s | 42.7 dB |
| camera mode, 60 fps | 12.8 / 16.1 ms | 37 ms | 5854 kbit/s | |
| camera mode, ffmpeg's testsrc2, I420 in | 8.6 / 10.8 ms | 17 ms | 3986 kbit/s | |
| 1280x720, screen mode, 1 thread | 23.0 / 25.2 ms | 27 ms | 628 kbit/s | |
| 1280x720, camera mode, 1 thread | 11.1 / 12.7 ms | 15 ms | 2504 kbit/s | |

The times include converting the frame from BGRX to I420 (1.7 ms at
1080p). Screen mode finds what scrolled, and codes the same picture in
well under half the bits, but takes longer than a frame lasts at 1080p
on this processor; so the encoder uses it up to 720p at 30 frames a
second and camera mode above. The decoder takes 2.8 ms for a 1080p frame.

One limit was found, and it matters for a screen. After a few frames
that cost far more than the bitrate gives, OpenH264 pays the debt back
with frames far smaller than it may send: run, 1080p at 6 Mbit/s, six
costly frames at the start were followed by about 130 frames of 4 kB
where 25 kB was the budget, at 26 dB where the same pictures otherwise
give 43 dB. That is what a desktop that appears, or a window brought to
the front, does. Its settings for the largest quantiser, the largest
bitrate, background detection, adaptive quantisation and scene change
detection do not change it; a key frame forced after the burst brings
the picture back in about 30 frames. The VA-API encoder does not do
this. So the encoder of package `openh264` forces that key frame itself:
it sees the burst in the sizes of the frames (half a second of bitrate
spent above the bitrate by frames that are not key frames), waits until
a third of a second has passed without a costly frame, and asks for one
key frame, once in ten seconds at most. Run, the same burst: the
pictures of the third second are 41.7 dB from what was drawn, and
26.4 dB without it (`EncoderOptions.KeepDebt`). The key frame forgives
the debt, so the stream is above its bitrate over those seconds.

A second limit has no remedy here. OpenH264 does not follow motion that
is uneven: the same pictures at 1080p and 6 Mbit/s give 43 dB when each
frame is one picture later than the last, or two, and 26 dB when the
steps alternate between one and two, though the text then scrolls by 3
and 6 pixels. Screen and camera mode, the complexity setting and more
reference frames give the same; a key frame does not help, and the
frames do not even use the bitrate. That is what frames dropped at
random do to a scrolling screen, and it is why the test of the whole
pipeline, whose loop is too slow for 30 frames a second with this
encoder at 1080p, asks little of it. The text of the test pictures is
noise, which is the hardest case for a search of motion; real text was
not measured. VA-API gives 42.7 dB on those same frames.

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
| ultrafast | 2.3 ms | 1409 kbit/s | 27.6 dB |
| ultrafast | 2.3 ms | 3137 kbit/s | 38.3 dB |
| superfast | 3.3 ms | 1363 kbit/s | 28.6 dB |
| superfast | 3.7 ms | 3049 kbit/s | 38.2 dB |
| veryfast | 4.3 ms | 1314 kbit/s | 31.4 dB |
| veryfast | 5.1 ms | 2551 kbit/s | 41.9 dB |

PSNR in the tables of this document is ffmpeg's, over luma and chroma, of the decoded
stream against the I420 pictures the encoder was given, frame by frame.

## Decoding

OpenH264 decodes Constrained Baseline, Main and High without interlace,
which is what calls send, in 2.8 ms for a 1080p frame (run). It is the
decoder where the GPU has none, and for what the GPU decoder refuses.

`videotoolbox` decodes with a `VTDecompressionSession`, one for each
set of parameter sets, and gives NV12 frames that are IOSurfaces. It
reads the headers itself first (`internal/avc`), to refuse what a call
does not send (B slices, pictures over a size) as unsupported, which
`auto` then gives to OpenH264, and to ask for a key frame after a gap
where VideoToolbox would show a damaged picture. Media Foundation takes
whole access units the same way (not written).

### On the GPU, with VA-API (run)

A call with several people decodes several streams, and that is where
the processor goes. VA-API decodes slices, and leaves the rest of H.264
to the caller: the driver is told, for each picture, what the parameter
sets and the slice header say, which pictures are references, and in
what order the slice numbers them. So `vaapi.Decoder` has a parser,
`internal/avc`:

- sequence and picture parameter sets, with scaling lists and the
  colour description of the VUI;
- slice headers, up to the first bit of slice data, which the driver
  wants counted;
- the picture order count, in its three kinds;
- the reference pictures: the sliding window, the memory management
  commands, long-term pictures, and the list of a P slice with its
  reordering.

What it does not decode it refuses, with an error that wraps
`ggvd.ErrUnsupported`: B slices, fields and interlace, slice groups, SP
and SI slices, and anything but 4:2:0 with 8 bits. (Slices out of
order are taken as a loss.) Encoders for calls (OpenH264, the hardware encoders, x264 with
`tune zerolatency`) send none of those. `auto.NewDecoder` then goes on
with OpenH264, from the next key frame, which it asks for. It keeps the
decoder of the GPU, and gives it the stream again at the first key
frame whose sequence parameters are other than those it refused: a
sender that shares a screen larger than `MaxWidth` and `MaxHeight` and
then a smaller one is decoded on the processor and then on the GPU
again. OpenH264 cannot tell a stream that it does not decode from one
that is damaged, and asks for a key frame for both; `auto` takes two
key frames in a row that fail for a stream that nothing here decodes,
and refuses it as unsupported from then on, so that the far end is not
asked for key frames without end. Run with VA-API and OpenH264: a
stream of 640x480 and one of 320x240 by turns under a limit of 320x240,
and a stream of fields from x264, which neither decodes.

The stream comes from other people, so the parser takes it as hostile.
Every number it reads has a bound, a read past the end is an error, no
size in the stream is allocated before it is checked, and the pictures
are no larger than `DecoderOptions.MaxWidth` and `MaxHeight`, since each
one is that much GPU memory seventeen times. A fuzz test walks streams
through the parser and the reference keeping (ten million inputs, none
failed). The slice data itself goes to the driver unread: what a driver
does with bad macroblocks is the driver's. The test that damages a
stream four hundred ways went through Intel's without a crash, and the
decoder decoded a whole stream after it.

A packet lost shows as a gap in the frame numbers or as a reference
that is not there, and so does a stream joined in the middle: Decode
then returns `ggvd.ErrKeyFrameNeeded` until a key frame comes, as the
OpenH264 decoder does. A picture whose first slice is missing is lost
too. One whose later slices are missing cannot be told from a whole one
without reading macroblocks, so what receives the packets is to drop a
frame that it has not all of.

Decoding is exact in H.264, so the test is strict: streams of x264
(Constrained Baseline; High with CABAC, the 8x8 transform, weighted
prediction, three references reordered, and scaling lists; three slices
a picture; a picture cropped to 130x98) come out the same as from
OpenH264 to the last sample, in every plane.

The frames are NV12 in CPU memory, copied from the surface, or with
`DecoderOptions.DMABuf` a DMA-BUF of red, green and blue that the video
processor of the GPU makes, which `videoview.Video.Take` draws as it is
(with ggfx's Vulkan driver; `videoview.DrawsDMABuf` says). Intel gives
it with the linear modifier. The decoder lends twelve such frames at a
time, and they outlive it.

1280x720 at 30 frames a second, 2.5 Mbit/s, each stream on a decoder
and a goroutine of its own, packets given at their rate for ten seconds
(`internal/cmd/benchdec`). The processor is that of the whole process:

| Decoder | Streams | A packet, median | 95% | Processor, of one core |
|---|---|---|---|---|
| `vaapi` | 1 | 1.8 ms | 2.1 ms | 4% |
| | 4 | 1.2 ms | 1.9 ms | 11% |
| | 9 | 1.2 ms | 1.9 ms | 22% |
| `vaapi`, DMA-BUF | 1 | 1.7 ms | 2.0 ms | 2.5% |
| | 4 | 1.4 ms | 1.8 ms | 6% |
| | 9 | 1.3 ms | 1.5 ms | 9% |
| `openh264` | 1 | 8.0 ms | 13.0 ms | 24% |
| | 4 | 4.1 ms | 8.6 ms | 57% |
| | 9 | 3.5 ms | 5.4 ms | 106% |

No packet of the GPU was done a frame late; three of OpenH264's 2700
were, with nine streams. The load on the GPU itself was not measured.
A single stream costs more a picture than nine because the processor
sleeps between its packets and runs slowly when it wakes.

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

Each backend is a package: `wlcapture`, `vaapi`, `openh264`, and the ones
to come. They return errors that wrap `ErrUnavailable` when the machine
lacks what they need, so an application tries one after another.

Beside them, `h264` walks the NAL units of a packet, which is where an
RTP payloader starts, and `videoview` is the ggui widget: a `Video` takes
frames from any goroutine and its views draw the last one, through a
texture written from CPU memory, or from the memory of the frame (see
below).

GPU memory is in the interface from the start: capture gives DMA-BUFs,
VA-API takes them, and ggfx shows them (`NewExternalDMABufImage`), so a
frame can go from the compositor to the encoder and to the window
without touching the processor. Both halves are written and run, from
`wlcapture`: to `vaapi`, and to the window with `Video.Take`. `portal`
takes no DMA-BUFs from PipeWire yet.

`Video.Take` takes a frame over, where `Show` copies it. A frame with a
DMA-BUF of red, green and blue becomes an image of ggfx
(`NewExternalDMABufImage`) for each view that paints it, and goes back
to its source when another frame has taken its place and the GPU is done
with the image, so the source lends several frames at once, as
`wlcapture` does with its four buffers. ggfx draws a DMA-BUF with its
Vulkan driver alone, which a program has when it is built with the tag
`ggfxzig`; the default driver of ggui is OpenGL, with which the first
frame is refused, and that frame and all after it are copied as `Show`
copies them. `Video.Direct` tells which of the two happens. Run with
both drivers on this machine, the viewer on one headless output showing
another that played the test pictures, and its output captured: the
pictures are in their place, in order, 30 a second, and as close to what
was drawn as the copied ones (the comparison is of a picture scaled down
by the window, so it tells that the colours and the order of the
channels are right, and not more). On macOS the
same role is an IOSurface: `Frame.CVPixelBuffer`, which `sckit` and the
decoder of `videotoolbox` fill and its encoder takes; the window does
not draw from it yet, and copies. On Windows it would be a Direct3D
texture, for which `Frame` has no field while nothing there takes one.

## What is and is not tested

Run on the machine above, and on nothing else:

- The root package: conversions between the pixel formats, frames,
  pools.
- `openh264`: encode, decode, bitrate change, forced key frames, loss.
- `vaapi`: the three profiles and a size that is cropped, each decoded
  by OpenH264 and compared with what went in; bitrate change; key
  frames forced and by interval. Its decoder: streams of x264 compared
  sample by sample with what OpenH264 decodes, its own encoder's
  streams, loss, a start in the middle, damage, frames in GPU memory
  (read back by encoding them again). On Intel's iHD driver alone.
- `internal/avc`: the headers of those streams against what ffmpeg's
  trace_headers reads, and a fuzz test.
- `wlcapture`: an output, on a headless output of Hyprland that the
  tests make and take away, with pictures they draw. The user's screens
  were not captured.
- `portal`: its parts against stand-ins, and the real portal of
  Hyprland on a headless output, as Capture says.
- The whole: that output playing at 30 pictures a second, captured,
  encoded by each encoder, decoded and checked picture by picture
  (`wlcapture/pipeline_test.go`); and the same with frames in GPU
  memory alone, which VA-API can only take without a copy.
- `videoview`: with ggui's probe, which has no GPU; and once by hand,
  the viewer example running on a headless output that was then
  captured, which showed the decoded pictures, 30 a second. Frames
  drawn from GPU memory were run the same way, by hand, and have unit
  tests only for who releases them. The last such run had every step
  on the GPU: captured to a DMA-BUF, encoded and decoded by VA-API, and
  the decoded DMA-BUF drawn.
- The measurements in this document.

Run on the machines of GitHub, by the tests at every push, and on no
real Mac or PC:

- `sckit`, `videotoolbox` and `openh264` on macOS, and `wgc` and
  `openh264` on Windows, as the sections above say, with windows that
  the tests show and pictures that they draw.

Not run: the widget and the viewer on macOS and Windows, which only
build; a real Mac or PC ([real-machines.md](real-machines.md)); AMD and NVIDIA GPUs; GNOME
and KDE; OpenH264 before 2.1 (the tests of `openh264` were run with
Cisco's builds of 2.1.1, 2.2.0, 2.3.1, 2.4.1, 2.5.0, 2.5.1 and 2.6.0, and
with 2.7.0 of nixpkgs; 2.4 decodes High profile one frame late, since
asking it for each picture at once, as the others are asked, makes it
fail at the fourth); the dialog of the portal with a person choosing
(the real portal of Hyprland was run with a script for its dialog, see
Capture). Not
written: B frames and interlace in the GPU decoders, an encoder of the
GPU on Windows. What this document says about those is a plan or a
reading of documentation, and the sections say which.
