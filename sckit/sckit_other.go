//go:build !darwin || ios || !(amd64 || arm64)

package sckit

import (
	"context"
	"fmt"

	"github.com/ggstaxx/ggvd"
)

// Source is a capture session.
type Source struct{}

var errNotMac = fmt.Errorf("sckit: %w: ScreenCaptureKit is an interface of macOS", ggvd.ErrUnavailable)

// Allowed reports false: there is no ScreenCaptureKit here.
func Allowed() bool { return false }

// Request reports false: there is no ScreenCaptureKit here.
func Request() bool { return false }

// Displays fails: there is no ScreenCaptureKit here.
func Displays() ([]Display, error) { return nil, errNotMac }

// Windows fails: there is no ScreenCaptureKit here.
func Windows() ([]Window, error) { return nil, errNotMac }

// Open fails: there is no ScreenCaptureKit here.
func Open(Options) (*Source, error) { return nil, errNotMac }

// ReadFrame fails.
func (*Source) ReadFrame(context.Context) (*ggvd.Frame, error) { return nil, errNotMac }

// Close does nothing.
func (*Source) Close() error { return nil }
