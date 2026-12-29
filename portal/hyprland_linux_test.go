package portal

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/internal/wltest"
	"github.com/ggstaxx/ggvd/vaapi"
)

// realPortal is the real xdg-desktop-portal and its Hyprland backend,
// run for a test and away from the desktop's own:
//
//   - on a session bus of the test's own, which starts no services, so
//     that nothing of the desktop is started a second time;
//   - with configuration, data and runtime directories of the test's
//     own. The runtime directory has links to the sockets of the
//     compositor and of PipeWire and nothing else;
//   - with a picker that shows no dialog, and names the one output the
//     test made, or nothing at all.
//
// So no dialog appears, and nothing is captured but a headless output
// that the test makes, draws on and takes away.
type realPortal struct {
	output string
	dir    string
}

// picked is how many times the picker ran.
func (p *realPortal) picked(t *testing.T) int {
	data, err := os.ReadFile(filepath.Join(p.dir, "picked"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// cancel has the picker name nothing from now on, as a dialog that is
// closed.
func (p *realPortal) cancel(t *testing.T) {
	if err := os.WriteFile(filepath.Join(p.dir, "cancel"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// failedUnits are the user's services that have failed.
func failedUnits() string {
	out, err := exec.Command("systemctl", "--user", "--failed", "--no-legend", "--plain").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// startRealPortal starts the portal, or skips the test. It wants
// GGVD_TEST_HYPRLAND=1 in a Hyprland session, and the programs named by
// GGVD_TEST_PORTAL_FRONTEND, the directory of xdg-desktop-portal and
// xdg-permission-store, and GGVD_TEST_PORTAL_HYPRLAND, where
// xdg-desktop-portal-hyprland is installed. The development shell of the
// flake sets the two.
func startRealPortal(t *testing.T) *realPortal {
	t.Helper()
	frontend, backend := os.Getenv("GGVD_TEST_PORTAL_FRONTEND"), os.Getenv("GGVD_TEST_PORTAL_HYPRLAND")
	if os.Getenv("GGVD_TEST_HYPRLAND") != "1" || frontend == "" || backend == "" {
		t.Skip("GGVD_TEST_HYPRLAND=1 with GGVD_TEST_PORTAL_FRONTEND and GGVD_TEST_PORTAL_HYPRLAND runs the real portal on a headless output")
	}
	runtime, display := os.Getenv("XDG_RUNTIME_DIR"), os.Getenv("WAYLAND_DISPLAY")
	if runtime == "" || display == "" || os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		t.Skip("not in a Hyprland session")
	}
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon to run a bus of the test's own")
	}
	if _, err := loadPipeWire(); err != nil {
		t.Skip(err)
	}
	before := failedUnits()
	t.Cleanup(func() {
		if after := failedUnits(); after != before {
			t.Errorf("services of the user failed during the test:\n%s\nbefore it:\n%s", after, before)
		}
	})

	// The path of a socket is short: under a long temporary directory
	// the bus and the compositor could not be reached.
	dir, err := os.MkdirTemp("", "ggvd-portal-")
	if err == nil && len(dir) > 60 {
		os.Remove(dir)
		dir, err = os.MkdirTemp("/tmp", "ggvd-portal-")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := &realPortal{output: fmt.Sprintf("ggvd-portal-%d", os.Getpid()), dir: dir}
	path := func(name ...string) string { return filepath.Join(append([]string{p.dir}, name...)...) }
	write := func(name, text string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	// What the backend runs in place of its dialog. "r" lets the choice
	// be restored from a token.
	write(path("pick"), "#!/bin/sh\necho run >> "+path("picked")+"\n[ -e "+path("cancel")+" ] && exit 1\necho \"[SELECTION]r/screen:"+p.output+"\"\n", 0o700)
	write(path("config", "hypr", "xdph.conf"), "screencopy {\n  custom_picker_binary = "+path("pick")+"\n}\n", 0o600)
	write(path("config", "xdg-desktop-portal", "portals.conf"), "[preferred]\ndefault=hyprland\n", 0o600)
	write(path("bus.conf"), `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=`+path("bus")+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`, 0o600)
	for _, dir := range []string{"data", "cache", "runtime"} {
		if err := os.MkdirAll(path(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{display, "pipewire-0", "hypr"} {
		if err := os.Symlink(filepath.Join(runtime, name), path("runtime", name)); err != nil {
			t.Fatal(err)
		}
	}

	env := append(os.Environ(),
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+path("bus"),
		"XDG_RUNTIME_DIR="+path("runtime"),
		"XDG_CONFIG_HOME="+path("config"),
		"XDG_DATA_HOME="+path("data"),
		"XDG_CACHE_HOME="+path("cache"),
		"XDG_CURRENT_DESKTOP=Hyprland",
		"XDG_DESKTOP_PORTAL_DIR="+filepath.Join(backend, "share", "xdg-desktop-portal", "portals"),
	)
	run := func(name string, program string, args ...string) {
		cmd := exec.Command(program, args...)
		cmd.Env = env
		log, err := os.Create(path(name + ".log"))
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			log.Close()
			t.Skipf("%s: %v", program, err)
		}
		t.Cleanup(func() {
			cmd.Process.Kill()
			cmd.Wait()
			log.Close()
			if t.Failed() {
				if text, err := os.ReadFile(path(name + ".log")); err == nil {
					lines := strings.Split(strings.TrimSpace(string(text)), "\n")
					t.Logf("the last of what %s wrote:\n%s", name, strings.Join(lines[max(len(lines)-25, 0):], "\n"))
				}
			}
		})
	}

	run("bus", daemon, "--config-file="+path("bus.conf"), "--nofork", "--nopidfile")
	for range 100 {
		if _, err := os.Stat(path("bus")); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+path("bus"))
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	owned := func(name string) {
		t.Helper()
		for range 200 {
			var has bool
			if conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, name).Store(&has) == nil && has {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("nothing took the name %s", name)
	}

	// The output, before the backend looks for outputs. One test at a
	// time changes the outputs: see wltest.Lock.
	unlock, err := wltest.Lock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	if out, err := exec.Command("hyprctl", "output", "create", "headless", p.output).CombinedOutput(); err != nil {
		t.Skipf("hyprctl output create: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("hyprctl", "output", "remove", p.output).CombinedOutput(); err != nil {
			t.Errorf("hyprctl output remove %s: %v: %s", p.output, err, out)
		}
	})
	there := false
	for range 100 {
		out, _ := exec.Command("hyprctl", "monitors").Output()
		if there = strings.Contains(string(out), "Monitor "+p.output+" "); there {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !there {
		t.Fatalf("the output %s did not appear", p.output)
	}

	run("permission-store", filepath.Join(frontend, "xdg-permission-store"))
	owned("org.freedesktop.impl.portal.PermissionStore")
	run("backend", filepath.Join(backend, "libexec", "xdg-desktop-portal-hyprland"))
	owned("org.freedesktop.impl.portal.desktop.hyprland")
	run("frontend", filepath.Join(frontend, "xdg-desktop-portal"))
	owned(portalName)
	return p
}

// The real portal of Hyprland, on a headless output with the pictures of
// the test: every frame is one of the pictures to the pixel, they come
// in order with times that go forward, the choice is restored from its
// token without the picker, and a picker that names nothing is
// ErrCancelled.
func TestPortalOfHyprland(t *testing.T) {
	p := startRealPortal(t)
	t.Run("memory", func(t *testing.T) { portalOfHyprland(t, p, false) })
	// And in GPU memory: the same, with every frame a DMA-BUF that is
	// read through its mapping.
	t.Run("GPU memory", func(t *testing.T) { portalOfHyprland(t, p, true) })
}

func portalOfHyprland(t *testing.T, p *realPortal, gpu bool) {
	before := p.picked(t)
	defer os.Remove(filepath.Join(p.dir, "cancel"))
	screen, err := wltest.Show(p.output)
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	// The compositor brings a new surface in with an animation. The
	// stream is to begin on a picture that stands still, so that what
	// it begins with can be told.
	time.Sleep(2 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	src, err := Open(ctx, Options{Kinds: Screens, Persist: true, DMABuf: gpu})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if n := p.picked(t) - before; n != 1 {
		t.Errorf("the picker ran %d times for one Open", n)
	}
	token := src.RestoreToken()
	if token == "" {
		t.Error("no restore token, though one was asked for")
	}

	want := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
	same := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
	// The buffers of the desktop that frames came in.
	buffers := map[uint64]bool{}
	// read takes a frame and says which picture it is, or -1 for a
	// frame that is none of them.
	read := func(src *Source, within time.Duration) (n int, pts time.Duration, err error) {
		c, stop := context.WithTimeout(ctx, within)
		defer stop()
		f, err := src.ReadFrame(c)
		if err != nil {
			return 0, 0, err
		}
		defer f.Release()
		if f.Width != screen.Width || f.Height != screen.Height || !f.Format.IsRGB() {
			t.Fatalf("a frame of %v %dx%d for an output of %dx%d", f.Format, f.Width, f.Height, screen.Width, screen.Height)
		}
		if gpu {
			d := f.DMABuf
			if d == nil {
				out, _ := exec.Command("sh", "-c", "pw-dump | jq -c \".[] | select(.info.props[\\\"media.class\\\"]==\\\"Video/Source\\\") | {n: .info.props[\\\"node.name\\\"], f: .info.params.EnumFormat}\"").CombinedOutput()
				t.Logf("ZZ %s", out)
				t.Skip("the portal gives no frames in GPU memory")
			}
			if len(d.Planes) != 1 || d.Planes[0].FD < 0 || int(d.Planes[0].Stride) < 4*f.Width || d.FourCC != f.Format.FourCC() || !f.InMemory() {
				t.Fatalf("a DMA-BUF of %+v, mapped %v", d, f.InMemory())
			}
			var st unix.Stat_t
			if err := unix.Fstat(d.Planes[0].FD, &st); err != nil {
				t.Fatal(err)
			}
			buffers[st.Ino] = true
		} else if f.DMABuf != nil {
			t.Fatal("a frame in GPU memory that was not asked for")
		}
		if err := ggvd.Convert(same, f); err != nil {
			t.Fatal(err)
		}
		n = ggvdtest.Number(same)
		ggvdtest.Draw(want, n)
		if db := ggvdtest.PSNR(want, same); !math.IsInf(db, 1) {
			t.Logf("a frame at %v is %.1f dB from picture %d", f.PTS, db, n)
			n = -1
		}
		return n, f.PTS, nil
	}

	// The start: the first frame is the picture that stands there.
	n, last, err := read(src, 10*time.Second)
	if err != nil {
		t.Fatalf("the first frame: %v", err)
	}
	if n != 0 {
		t.Errorf("the stream begins with a frame that is not the picture on the output (%d)", n)
	}

	// Then the pictures change, 30 a second.
	screen.Animate(30)
	start := time.Now()
	seen := map[int]bool{}
	wrong, back, stuck := 0, 0, 0
	lastN := 0
	const frames = 120
	for i := range frames {
		n, pts, err := read(src, 10*time.Second)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if pts <= last {
			stuck++
		}
		last = pts
		if n < 0 {
			wrong++
			continue
		}
		if n < lastN {
			back++
		}
		lastN = n
		seen[n] = true
	}
	took := time.Since(start)
	t.Logf("%d frames in %v: %d pictures of them, the last picture %d, in %d buffers of the GPU", frames, took.Round(time.Millisecond), len(seen), lastN, len(buffers))
	if wrong > 0 {
		t.Errorf("%d of %d frames are no picture that was drawn", wrong, frames)
	}
	if back > 0 {
		t.Errorf("%d frames came after a later picture", back)
	}
	if stuck > 0 {
		t.Errorf("%d frames have a time that is not after the frame before", stuck)
	}
	if len(seen) < frames/2 {
		t.Errorf("%d pictures in %d frames", len(seen), frames)
	}

	// A frame that is kept while the next is read, as a window keeps
	// the one it shows, does not stop the stream: the desktop has
	// buffers to go on with.
	if gpu {
		var kept *ggvd.Frame
		pictures := map[int]bool{}
		for i := range 60 {
			c, stop := context.WithTimeout(ctx, 10*time.Second)
			f, err := src.ReadFrame(c)
			stop()
			if err != nil {
				t.Fatalf("frame %d with one kept: %v", i, err)
			}
			if err := ggvd.Convert(same, f); err != nil {
				t.Fatal(err)
			}
			pictures[ggvdtest.Number(same)] = true
			kept.Release()
			kept = f
		}
		kept.Release()
		if len(pictures) < 30 {
			t.Errorf("%d pictures in 60 frames while one frame was kept", len(pictures))
		}
		encodeFromGPU(t, ctx, src, screen.Width, screen.Height)
	}

	// Close ends a read that waits, and what comes after.
	done := make(chan error, 1)
	go func() {
		for {
			f, err := src.ReadFrame(ctx)
			if err != nil {
				done <- err
				return
			}
			f.Release()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	if err := src.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ggvd.ErrClosed) {
			t.Errorf("a read that Close ended: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end ReadFrame")
	}

	// The token brings the output back, and the picker is not asked.
	again, err := Open(ctx, Options{Kinds: Screens, Persist: true, RestoreToken: token, DMABuf: gpu})
	if err != nil {
		t.Fatalf("with the restore token: %v", err)
	}
	if n := p.picked(t) - before; n != 1 {
		t.Errorf("the picker ran %d times, though the second Open had a token", n)
	}
	if again.RestoreToken() == "" {
		t.Error("no new token from a restored session")
	}
	if n, _, err := read(again, 10*time.Second); err != nil || n < lastN {
		t.Errorf("the restored stream gave picture %d after %d: %v", n, lastN, err)
	}
	// Last, as the output is not the size of the pictures after it.
	if gpu {
		resizeWhileKept(t, ctx, again, p.output)
	}
	again.Close()

	// A picker that names nothing is a dialog that was closed.
	p.cancel(t)
	if src, err := Open(ctx, Options{Kinds: Screens}); !errors.Is(err, ErrCancelled) {
		if err == nil {
			src.Close()
		}
		t.Errorf("with a picker that chose nothing: %v", err)
	}
	if n := p.picked(t) - before; n != 2 {
		t.Errorf("the picker ran %d times in all, want 2", n)
	}
}

// encodeFromGPU gives frames of the portal to the encoder of the GPU
// without their pixels in CPU memory, so that it can only take the
// DMA-BUFs as they are, and holds what it coded to what was drawn. It is
// what a screen share does.
func encodeFromGPU(t *testing.T, ctx context.Context, src *Source, w, h int) {
	enc, err := vaapi.NewEncoder(ggvd.EncoderConfig{Width: w, Height: h, Bitrate: 6_000_000}, vaapi.EncoderOptions{Profile: vaapi.High})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Logf("no encoder on the GPU to give the frames to: %v", err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	dec, err := vaapi.NewDecoder(vaapi.DecoderOptions{})
	if err != nil {
		t.Logf("no decoder to read the stream with: %v", err)
		return
	}
	defer dec.Close()
	want, back := ggvd.NewFrame(ggvd.FormatBGRX, w, h), ggvd.NewFrame(ggvd.FormatBGRX, w, h)
	last, sum, worst := -1, 0.0, math.Inf(1)
	const frames = 40
	for i := range frames {
		c, stop := context.WithTimeout(ctx, 10*time.Second)
		f, err := src.ReadFrame(c)
		stop()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		pkt, err := enc.Encode(&ggvd.Frame{Format: f.Format, Width: f.Width, Height: f.Height, PTS: f.PTS, DMABuf: f.DMABuf})
		f.Release()
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		out, err := dec.Decode(pkt)
		if err != nil || out == nil {
			t.Fatalf("frame %d: %v, %v", i, out, err)
		}
		err = ggvd.Convert(back, out)
		out.Release()
		if err != nil {
			t.Fatal(err)
		}
		n := ggvdtest.Number(back)
		if n < last {
			t.Fatalf("picture %d after picture %d", n, last)
		}
		last = n
		ggvdtest.Draw(want, n)
		db := ggvdtest.PSNR(want, back)
		sum, worst = sum+db, min(worst, db)
	}
	t.Logf("encoded from GPU memory: %.1f dB from what was drawn, the worst %.1f dB", sum/frames, worst)
	if sum/frames < 32 || worst < 28 {
		t.Errorf("the pictures coded from GPU memory are %.1f dB from what was drawn, and the worst %.1f dB", sum/frames, worst)
	}
}

// resizeWhileKept changes the size of the output while a frame of the
// old size is kept. The desktop then takes its buffers back and makes
// new ones: the frame that is kept must stay readable, giving it back
// must not hand the stream a buffer that it no longer has, and frames of
// the new size must come.
func resizeWhileKept(t *testing.T, ctx context.Context, src *Source, output string) {
	read := func() *ggvd.Frame {
		c, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		f, err := src.ReadFrame(c)
		if err != nil {
			t.Fatalf("a frame around the change of size: %v", err)
		}
		return f
	}
	kept := read()
	if kept.DMABuf == nil {
		t.Fatal("the frame to keep is not in GPU memory")
	}
	before := ggvd.NewFrame(ggvd.FormatBGRX, kept.Width, kept.Height)
	if err := ggvd.Convert(before, kept); err != nil {
		t.Fatal(err)
	}
	const w, h = 1280, 720
	// A rule for this output alone, in the running desktop: as Lua for
	// a Hyprland that is configured in it, as a keyword for an older.
	changed := false
	for _, args := range [][]string{
		{"eval", fmt.Sprintf("hl.monitor({ output = %q, mode = \"%dx%d@60\", position = \"auto\", scale = 1 })", output, w, h)},
		{"keyword", "monitor", fmt.Sprintf("%s,%dx%d@60,auto,1", output, w, h)},
	} {
		out, err := exec.Command("hyprctl", args...).CombinedOutput()
		if changed = err == nil && strings.TrimSpace(string(out)) == "ok"; changed {
			break
		}
	}
	if !changed {
		kept.Release()
		t.Log("this Hyprland does not change the size of an output on request: not run")
		return
	}
	old := 0
	var f *ggvd.Frame
	for until := time.Now().Add(15 * time.Second); ; old++ {
		if f = read(); f.Width == w && f.Height == h {
			break
		}
		f.Release()
		if time.Now().After(until) {
			t.Fatalf("no frame of %dx%d after the output took that size", w, h)
		}
	}
	if f.DMABuf == nil {
		t.Error("the frames of the new size are not in GPU memory")
	}
	// The frame of the old size is read again, and given back after its
	// buffer is gone.
	after := ggvd.NewFrame(ggvd.FormatBGRX, kept.Width, kept.Height)
	if err := ggvd.Convert(after, kept); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d more frames of the old size, then %dx%d; the kept frame is %.1f dB from what it was", old, f.Width, f.Height, ggvdtest.PSNR(before, after))
	kept.Release()
	f.Release()
	for range 10 {
		f := read()
		if f.Width != w || f.Height != h {
			t.Fatalf("a frame of %dx%d after the change to %dx%d", f.Width, f.Height, w, h)
		}
		f.Release()
	}
}
