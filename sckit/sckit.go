// Package sckit captures a display or a window of macOS through
// ScreenCaptureKit, without cgo. It needs macOS 12.3. Elsewhere every
// function returns an error that wraps ggvd.ErrUnavailable.
//
// macOS asks the user once whether the program may record the screen,
// and remembers the answer for the program (System Settings, Privacy
// and Security, Screen Recording). Until the user allows it, the
// functions here return [ErrPermission].
//
// A frame is the buffer that the system filled, an IOSurface, lent
// without a copy: its pixels can be read, and Frame.CVPixelBuffer is
// the buffer itself, which the encoder of macOS takes as it is.
package sckit

import (
	"errors"

	"github.com/ggstaxx/ggvd"
)

// ErrPermission is returned, wrapped, when the user has not allowed the
// program to record the screen.
var ErrPermission = errors.New("sckit: the user has not allowed this program to record the screen")

// Display is a screen.
type Display struct {
	// ID names the display for Options. It is the CGDirectDisplayID.
	ID uint32
	// X and Y are where the display is among the displays, and Width
	// and Height its size, all in points: the unit windows are placed
	// in, which is two pixels on a Retina display.
	X, Y, Width, Height int
	// PixelWidth and PixelHeight are the size of the frames of the
	// display.
	PixelWidth, PixelHeight int
}

// Window is a window of a program.
type Window struct {
	// ID names the window for Options. It is the CGWindowID.
	ID uint32
	// Title is what the title bar says, and may be empty.
	Title string
	// App is the name of the program, and BundleID its identifier, such
	// as com.apple.Safari.
	App      string
	BundleID string
	// PID is the process of the program.
	PID int
	// X, Y, Width and Height are where the window is, in points.
	X, Y, Width, Height int
	// OnScreen says that the window is shown, and not minimized, hidden
	// or on another desktop.
	OnScreen bool
	// Layer is zero for the ordinary windows of programs. The menu bar,
	// the Dock and the like are on other layers.
	Layer int
}

// Options say what to capture: one of Display and Window, or neither
// for the main display.
type Options struct {
	// Display is the ID of a display.
	Display uint32
	// Window is the ID of a window. The frames are the window alone,
	// whatever covers it, and follow its size.
	Window uint32
	// Cursor has the pointer drawn into the frames.
	Cursor bool
	// FrameRate is the most frames a second, 60 when zero. There are
	// fewer while little changes.
	FrameRate int
}

var _ ggvd.Source = (*Source)(nil)
