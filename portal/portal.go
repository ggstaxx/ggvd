// Package portal captures a screen or a window that the user picks in
// the desktop's own dialog: the ScreenCast portal of xdg-desktop-portal,
// which GNOME, KDE, wlroots compositors and sandboxes all have, with the
// frames coming over PipeWire.
//
// Open shows the dialog and waits for the choice:
//
//	src, err := portal.Open(ctx, portal.Options{Cursor: true})
//	if errors.Is(err, portal.ErrCancelled) {
//		return // the user closed the dialog
//	}
//	defer src.Close()
//	for {
//		frame, err := src.ReadFrame(ctx)
//		...
//		frame.Release()
//	}
//
// It needs a session bus with xdg-desktop-portal on it, and
// libpipewire-0.3, which is loaded at run time. Open returns an error
// that wraps ggvd.ErrUnavailable when either is missing.
package portal

import "errors"

// Kind is a kind of thing to capture. Kinds are added together.
type Kind uint32

const (
	// Screens are whole outputs.
	Screens Kind = 1 << iota
	// Windows are the windows of applications.
	Windows
)

// Options say what the dialog offers.
type Options struct {
	// Kinds is what the user may pick. Zero is screens and windows,
	// and what the desktop cannot capture is left out.
	Kinds Kind
	// Cursor has the pointer drawn into the frames.
	Cursor bool
	// Persist asks the desktop for a token that names the choice, for
	// RestoreToken of a later Open. The dialog may then offer the user
	// to have the choice remembered.
	Persist bool
	// RestoreToken is the token of an earlier Source. With one that the
	// desktop still knows, the same thing is captured without a dialog.
	// A token is good for one use: the Source gives the next.
	RestoreToken string
	// DMABuf has the frames in GPU memory as well, as DMA-BUFs, where
	// the desktop gives them: an encoder on the same GPU takes such a
	// frame without a copy, and so does a window that draws it. They
	// can still be read in CPU memory. A frame keeps a buffer of the
	// desktop until it is released, and the desktop has few: frames
	// that are held are frames the desktop cannot send.
	DMABuf bool
}

// ErrCancelled is what Open returns when the user closed the dialog
// without a choice.
var ErrCancelled = errors.New("portal: the user chose nothing")
