package ggvd

import (
	"context"
	"errors"
)

// Source is where frames come from: a screen, a window, a camera.
//
// A source of a screen has a frame when the screen changes, and none
// while it stays as it is: the time between two frames is not fixed, and
// each frame says when it was taken. The size of the frames may change
// too, as when a window is resized. An [Encoder] takes frames of one size,
// so a stream that follows the source makes a new one then.
type Source interface {
	// ReadFrame waits for the next frame and lends it: the caller
	// releases it. A source lends a few frames at a time and no more, so
	// one that is kept too long holds the next ones back. After the
	// source ends, by Close or by itself, ReadFrame returns ErrClosed or
	// what ended it.
	ReadFrame(ctx context.Context) (*Frame, error)
	// Close ends the source and frees what it holds. It may be called
	// while ReadFrame waits, which then returns. Frames still lent are
	// to be released before Close, as their memory goes with the source.
	Close() error
}

// ErrClosed is what a closed [Source], [Encoder] or [Decoder] returns.
var ErrClosed = errors.New("ggvd: closed")

// ErrUnavailable is returned, wrapped, by what cannot run on this
// machine: a library that is not installed, a device that lacks the
// codec, a compositor without the protocol. The caller tries another
// package.
var ErrUnavailable = errors.New("ggvd: not available on this system")
