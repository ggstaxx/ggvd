//go:build !linux

// Package wlcapture captures an output or a window of a Wayland
// compositor. It works on Linux alone: elsewhere every function returns
// an error that wraps ggvd.ErrUnavailable.
package wlcapture

import (
	"context"
	"fmt"

	"github.com/ggstaxx/ggvd"
)

// Output is a screen of the compositor.
type Output struct {
	Name          string
	Description   string
	Width, Height int
}

// Window is a window of the compositor.
type Window struct {
	ID    string
	Title string
	AppID string
}

// Options say what to capture.
type Options struct {
	Output string
	Window string
	Cursor bool
	DMABuf bool
}

// Source is a capture session.
type Source struct{}

var _ ggvd.Source = (*Source)(nil)

var errNoWayland = fmt.Errorf("wlcapture: %w: Wayland is a Linux interface", ggvd.ErrUnavailable)

// Outputs fails: there is no Wayland here.
func Outputs() ([]Output, error) { return nil, errNoWayland }

// Windows fails: there is no Wayland here.
func Windows() ([]Window, error) { return nil, errNoWayland }

// Open fails: there is no Wayland here.
func Open(Options) (*Source, error) { return nil, errNoWayland }

// ReadFrame fails.
func (*Source) ReadFrame(context.Context) (*ggvd.Frame, error) { return nil, errNoWayland }

// Close does nothing.
func (*Source) Close() error { return nil }
