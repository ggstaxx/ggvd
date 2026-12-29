//go:build linux

package wltest

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Lock waits until no other test of this user holds the compositor, and
// returns what gives it up again. A test that makes or takes away an
// output holds it for as long as its output is there: a compositor
// that gains or loses an output draws the others anew, with its
// animations, and a test that captures one of them at that moment
// captures those and not its pictures.
func Lock() (unlock func(), err error) {
	// A place that is the same for every test, whatever directories
	// its environment names: some tests have ones of their own.
	f, err := os.OpenFile(filepath.Join("/tmp", fmt.Sprintf("ggvd-test-outputs-%d.lock", os.Getuid())), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("wltest: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("wltest: %w", err)
	}
	// Closing the file gives the lock up, as the end of the process
	// does for a test that fails hard.
	return func() { f.Close() }, nil
}
