//go:build !windows || !(amd64 || arm64)

package wgc

import (
	"context"
	"fmt"

	"github.com/ggstaxx/ggvd"
)

// Source is a capture session.
type Source struct{}

var errNotWindows = fmt.Errorf("wgc: %w: Windows Graphics Capture is an interface of Windows", ggvd.ErrUnavailable)

// Displays fails: this is not Windows.
func Displays() ([]Display, error) { return nil, errNotWindows }

// Windows fails: this is not Windows.
func Windows() ([]Window, error) { return nil, errNotWindows }

// Open fails: this is not Windows.
func Open(Options) (*Source, error) { return nil, errNotWindows }

// ReadFrame fails.
func (*Source) ReadFrame(context.Context) (*ggvd.Frame, error) { return nil, errNotWindows }

// Close does nothing.
func (*Source) Close() error { return nil }
