// Package wgc captures a display or a window of Windows through Windows
// Graphics Capture, without cgo. It needs Windows 10 of May 2019 (1903)
// or later. Elsewhere every function returns an error that wraps
// ggvd.ErrUnavailable.
//
// Windows asks nobody for leave, and shows what is captured with a
// yellow border around it, which Windows 11 lets a program switch off:
// see Options.Border.
//
// The system fills textures of the GPU. A frame is a copy of one in CPU
// memory, which an encoder on the processor needs anyway.
package wgc

import "github.com/ggstaxx/ggvd"

// Display is a screen.
type Display struct {
	// ID names the display for Options. It is the HMONITOR, and holds
	// while the displays stay as they are.
	ID uintptr
	// Name is the name of the device, such as \\.\DISPLAY1.
	Name string
	// X and Y are where the display is among the displays, and Width
	// and Height its size, in pixels.
	X, Y, Width, Height int
	// Primary says that it is the main display.
	Primary bool
}

// Window is a window of a program.
type Window struct {
	// ID names the window for Options. It is the HWND.
	ID uintptr
	// Title is what the title bar says.
	Title string
	// PID is the process of the program.
	PID int
	// X, Y, Width and Height are where the window is, in pixels, with
	// the borders that Windows keeps invisible around it.
	X, Y, Width, Height int
}

// Options say what to capture: one of Display and Window, or neither
// for the main display.
type Options struct {
	// Display is the ID of a display.
	Display uintptr
	// Window is the ID of a window. The frames are the window alone,
	// whatever covers it, and follow its size. Windows captures the
	// windows of programs: not a window inside another, nor one that
	// is kept out of the taskbar as a tool window is.
	Window uintptr
	// Cursor has the pointer drawn into the frames. Windows before
	// Windows 10 of May 2020 (2004) draw it whatever this says.
	Cursor bool
	// Border leaves the yellow border around what is captured, which is
	// switched off otherwise where Windows allows it: from Windows 11.
	Border bool
}

var _ ggvd.Source = (*Source)(nil)
