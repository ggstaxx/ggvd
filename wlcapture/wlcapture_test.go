//go:build linux

package wlcapture_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/ggvdtest"
	"github.com/ggstaxx/ggvd/internal/wltest"
	"github.com/ggstaxx/ggvd/wlcapture"
)

// headless is the output TestMain made, or empty.
var headless string

// TestMain gives the tests an output they may draw on and capture.
// GGVD_TEST_OUTPUT names one. Without it, GGVD_TEST_HYPRLAND=1 has a
// headless output made in the Hyprland the tests run in, and taken away
// after. Without either the tests are skipped: they never capture an
// output they were not given.
func TestMain(m *testing.M) {
	code := func() int {
		if os.Getenv("GGVD_TEST_OUTPUT") == "" && os.Getenv("GGVD_TEST_HYPRLAND") == "1" {
			// One test at a time changes the outputs: see wltest.Lock.
			unlock, err := wltest.Lock()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			defer unlock()
			name := fmt.Sprintf("ggvd-test-%d", os.Getpid())
			if out, err := exec.Command("hyprctl", "output", "create", "headless", name).CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "hyprctl output create: %v: %s\n", err, out)
				return 1
			}
			defer func() {
				if out, err := exec.Command("hyprctl", "output", "remove", name).CombinedOutput(); err != nil {
					fmt.Fprintf(os.Stderr, "hyprctl output remove %s: %v: %s\n", name, err, out)
				}
			}()
			headless = name
		}
		return m.Run()
	}()
	os.Exit(code)
}

func testOutput(t *testing.T) string {
	t.Helper()
	name := os.Getenv("GGVD_TEST_OUTPUT")
	if name == "" {
		name = headless
	}
	if name == "" {
		t.Skip("no output to capture: set GGVD_TEST_OUTPUT, or GGVD_TEST_HYPRLAND=1 in Hyprland")
	}
	// A new output is there when the compositor lists it.
	for range 50 {
		outputs, err := wlcapture.Outputs()
		if errors.Is(err, ggvd.ErrUnavailable) {
			t.Skip(err)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range outputs {
			if o.Name == name {
				return name
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the output %s did not appear", name)
	return ""
}

func TestCaptureOutput(t *testing.T) {
	t.Run("shared memory", func(t *testing.T) { captureOutput(t, false) })
	t.Run("GPU memory", func(t *testing.T) { captureOutput(t, true) })
}

// captureOutput captures pictures drawn on the output, into shared
// memory or into buffers of the GPU, and holds them to what was drawn.
func captureOutput(t *testing.T, gpu bool) {
	output := testOutput(t)
	screen, err := wltest.Show(output)
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()

	src, err := wlcapture.Open(wlcapture.Options{Output: output, DMABuf: gpu})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if gpu {
		f, err := src.ReadFrame(ctx)
		if err != nil {
			t.Fatal(err)
		}
		d := f.DMABuf
		f.Release()
		if d == nil {
			t.Skip("the frames are not in GPU memory: no libgbm, or a compositor that takes no linear buffers")
		}
		if len(d.Planes) != 1 || d.Planes[0].FD < 0 || int(d.Planes[0].Stride) < 4*screen.Width {
			t.Fatalf("a DMA-BUF of %+v", d)
		}
	}

	want := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
	var last time.Duration
	for _, n := range []int{0, 5, 6, 77} {
		if err := screen.Draw(n); err != nil {
			t.Fatal(err)
		}
		ggvdtest.Draw(want, n)
		// The compositor may hand over frames from before the picture
		// was drawn, and it brings a new surface in with an animation:
		// the frames are read until one is the picture, to the pixel.
		var got *ggvd.Frame
		same := ggvd.NewFrame(ggvd.FormatBGRX, screen.Width, screen.Height)
		psnr := 0.0
		for got == nil {
			f, err := src.ReadFrame(ctx)
			if err != nil {
				t.Fatalf("picture %d: %v, and the last frame was %.1f dB from it", n, err, psnr)
			}
			if f.Width != screen.Width || f.Height != screen.Height || !f.Format.IsRGB() {
				t.Fatalf("a frame of %v %dx%d for an output of %dx%d", f.Format, f.Width, f.Height, screen.Width, screen.Height)
			}
			if err := ggvd.Convert(same, f); err != nil {
				t.Fatal(err)
			}
			if psnr = ggvdtest.PSNR(want, same); math.IsInf(psnr, 1) {
				got = f
				break
			}
			f.Release()
		}
		if n != 0 && got.PTS <= last {
			t.Errorf("picture %d: time %v after %v", n, got.PTS, last)
		}
		last = got.PTS
		got.Release()
	}
}

func TestReadFrameEndsWithContext(t *testing.T) {
	output := testOutput(t)
	screen, err := wltest.Show(output)
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	src, err := wlcapture.Open(wlcapture.Options{Output: output})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	// Frames until the output is still, then one that never comes.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		f, err := src.ReadFrame(ctx)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			// And the source goes on after.
			if err := screen.Draw(9); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			f, err := src.ReadFrame(ctx)
			if err != nil {
				t.Fatalf("after a wait that was cut short: %v", err)
			}
			f.Release()
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		f.Release()
	}
	t.Fatal("the output never came to rest")
}

func TestCloseEndsReadFrame(t *testing.T) {
	output := testOutput(t)
	screen, err := wltest.Show(output)
	if err != nil {
		t.Fatal(err)
	}
	defer screen.Close()
	src, err := wlcapture.Open(wlcapture.Options{Output: output})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		for {
			f, err := src.ReadFrame(context.Background())
			if err != nil {
				result <- err
				return
			}
			f.Release()
		}
	}()
	time.Sleep(300 * time.Millisecond)
	src.Close()
	select {
	case err := <-result:
		if !errors.Is(err, ggvd.ErrClosed) {
			t.Errorf("ReadFrame returned %v after Close", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFrame did not return after Close")
	}
}

func TestNoSuchOutput(t *testing.T) {
	_, err := wlcapture.Open(wlcapture.Options{Output: "no-such-output"})
	if errors.Is(err, ggvd.ErrUnavailable) {
		t.Skip(err)
	}
	if err == nil {
		t.Fatal("no error for an output that is not there")
	}
}
