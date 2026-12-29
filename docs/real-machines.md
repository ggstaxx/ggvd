# What a real Mac or Windows PC has to show

The macOS and Windows packages were written without such a machine. They
run in the virtual machines that GitHub gives to tests: one display of
1024x768, no HDR, nobody to answer a dialog, on Windows no GPU at all,
and on the Mac a GPU and a video encoder that belong to the virtual
machine. What those machines cannot show is listed here, with the
command for each, after what one person has since run on real ones.
Everything else in [design.md](design.md) that is marked "run" was run
in the virtual machines.

## What has been run so far

One person has run the tests on real machines, and said so in
[pull request 1](https://github.com/ggstaxx/ggvd/pull/1). What follows
is what that text states, and no more.

- A Mac with Apple silicon and three displays: one of 1080x1920 at each
  side of a 5K Retina display (2560x1440 points, 5120x2880 pixels, two
  pixels a point), with Go 1.27.5 and OpenH264 2.6.0.
  `CGO_ENABLED=0 go test -count=1 ./...` passed in every package
  (`sckit`, `videotoolbox`, `openh264`, `auto`, `videoview`,
  `internal/avc`), and so did `go test -race -shuffle=on -count=1 ./...`.
  Among the tests of `sckit` were the display of 5120x2880 captured,
  encoded from its buffers and decoded again, and the pointer on the
  Retina display.
- A PC with Windows 11 Pro (amd64), with Go 1.27.1 and OpenH264 2.6.0:
  `go vet ./...`, `CGO_ENABLED=0 go test ./...` and
  `go test -race -shuffle=on ./...` passed (`wgc`, `openh264`, `auto`,
  `videoview`), and `examples/viewer` builds.

That run found two faults, which the pull request mends: without a
display named, `sckit` took the first display that ScreenCaptureKit
lists, which is not always the main one, and the parser of `internal/avc`
refused pictures wider than 4096 pixels, so a 5K display could not be
decoded. A decoder still takes pictures up to 3840x2160 unless it is
told a larger size (`MaxWidth` and `MaxHeight` in its options, and in
those of `auto`).

Still open, since the text says nothing of them or nobody has run them:

- The permission dialog of macOS, and what a terminal that was never
  allowed sees (macOS 1 below).
- HDR, on either system.
- The viewer: on Windows it was built, not said to have been run; on
  macOS nothing is said of it. So whether a window of ggui opens there,
  and what the picture looks like, is not known.
- The numbers of the real hardware: how long the encoder of a real Mac
  takes for a frame, and how it follows the bitrate. The tests passed;
  what they printed was not sent.
- An Intel Mac.
- macOS 12 and 13, where `sckit` takes the scale of a window from the
  display under its middle (macOS 14 tells it). Which macOS the Mac
  above has is not said.
- `TestMainDisplay`, which was written after that run, on a Mac with
  several displays: it has only run on the one display of the virtual
  machine.
- A display that is turned, as the two at the sides are, captured and
  looked at; a window dragged from one display to another.
- On Windows: whether the yellow border is gone on Windows 11, display
  scaling other than 100%, several displays, a real GPU, a window that
  is minimized, a full screen game.
- An encoder of the GPU on Windows, which is not written.

## What to run

If you have such a machine and a quarter of an hour, run the commands,
and send what they print with the answers to the questions. Each command
prints what it finds; `-v` matters. Nothing is recorded or sent
anywhere: the tests capture a window that they show themselves, a small
one that changes its color five times a second, and keep no picture.

Both need Go 1.27 or later and this repository:

```sh
git clone https://github.com/ggstaxx/ggvd
cd ggvd
```

## macOS

macOS 12.3 or later. The tests need the window program, which needs the
command line tools of Xcode (`xcode-select --install`):

```sh
clang -fobjc-arc -framework Cocoa sckit/testdata/window.m -o /tmp/ggvd-window
export GGVD_TEST_MAC_WINDOW=/tmp/ggvd-window
```

1. The permission dialog. In a terminal that was never allowed to record
   the screen:

   ```sh
   go test -v -count=1 -run 'TestLists|TestDisplay' ./sckit
   ```

   Does it skip, and say to allow the terminal in System Settings,
   Privacy and Security, Screen Recording? Does macOS show a dialog of
   its own, and at which moment? Allow the terminal there, start the terminal again, and run it once
   more: does it pass now?

2. Capture, with the display as it is: a Retina display, several
   displays, a display that is turned.

   ```sh
   go test -v -count=1 ./sckit
   ```

   Wanted: all pass. The lines to send are those of `TestLists` (each
   display with its size in points and in pixels) and of `TestWindow`
   ("N pixels in a point": 2 on a Retina display, which the runner does
   not have; the test has passed on one, see above). With a second display, drag the test window
   over to it while `TestWindow` runs, once: does the test still pass?
   Since macOS 15 the system also reminds the user every month that the
   program records the screen; say if it does in the middle of a test.

3. The encoder and the decoder of the real hardware.

   ```sh
   go test -v -count=1 ./videotoolbox ./auto
   ```

   Wanted: all pass. The lines to send are those of `TestEncodeDecode`
   (the name of the encoder, whether it is hardware, and the time a
   frame takes, with the longest) and of `TestSetBitrate` (the bitrate
   that came out for 2000 and for 500 kbit/s, and the frames left out).
   On an Intel Mac say so: there the encoder of the system may refuse
   Constrained Baseline or hold frames back, and the tests will tell.

4. The whole, by eye, with HDR if the display has it.

   ```sh
   go run ./examples/viewer
   ```

   In the list "Source", pick a display, then a window. Is the picture
   right, and do the colors look as they do on the screen itself, also
   with HDR switched on for the display and something bright shown? (The
   frames are 8 bits of sRGB; HDR content is expected to look dimmer or
   flatter than on the screen, and not garbled.) Does the pointer show?
   Does resizing the captured window keep the picture right? The line
   under the picture names the encoder and what a frame costs. ggui
   itself was never run on a Mac by this project either: if the window
   does not open at all, that is worth knowing as well.

## Windows

Windows 10 of May 2019 (1903) or later, 64 bits.

1. Capture.

   ```sh
   go test -v -count=1 ./wgc
   ```

   Wanted: all pass. During the tests a yellow border may be drawn
   around the small test window or the screen: on Windows 11 there
   should be none, on Windows 10 there is one and no way to remove it.
   Which Windows is it, and was there a border? Send the lines of
   `TestLists` (each display) and of `TestDisplay` (frames in 3 s). With
   display scaling other than 100% say so: the test window is then
   larger in pixels than the 400x300 it asks for, and `TestWindow` says
   what it got.

2. With OpenH264, the captured frames encoded and decoded. Get
   `openh264-2.6.0-win64.dll.bz2` from the
   [releases of OpenH264](https://github.com/cisco/openh264/releases),
   unpack it, and name the file (PowerShell):

   ```powershell
   $env:GGVD_OPENH264_LIBRARY = "C:\path\to\openh264-2.6.0-win64.dll"
   go test -v -count=1 ./openh264 ./wgc
   ```

   Wanted: all pass, `TestEncodeWhatIsCaptured` among them.

3. The whole, by eye: several displays, HDR, a game.

   ```powershell
   go run ./examples/viewer
   ```

   In the list "Source", pick each display, then a window. Is the
   picture right? With HDR switched on for a display, are the colors
   close to those of the screen, or washed out (the frames are 8 bits
   of sRGB, which Windows is expected to convert to)? A window that is minimized gives no new frames
   until it is shown again; a full screen game that owns the display
   may give none at all: say what happens. ggui itself was never run on
   Windows by this project: if the window does not open, that is worth
   knowing as well.

There is no encoder of the GPU on Windows yet: OpenH264 encodes on the
processor. Media Foundation would give one, and its hardware encoders
cannot be run in the virtual machines at all, so that is where a real
machine will be needed most.
