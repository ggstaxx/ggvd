//go:build !linux

package portal

import (
	"context"
	"fmt"

	"github.com/ggstaxx/ggvd"
)

// Source is a capture through the portal, which there is none of on this
// system.
type Source struct{}

var _ ggvd.Source = (*Source)(nil)

var errNoPortal = fmt.Errorf("portal: %w: xdg-desktop-portal is of Linux desktops", ggvd.ErrUnavailable)

// Open fails: there is no portal here.
func Open(context.Context, Options) (*Source, error) { return nil, errNoPortal }

// ReadFrame fails.
func (*Source) ReadFrame(context.Context) (*ggvd.Frame, error) { return nil, errNoPortal }

// RestoreToken is empty.
func (*Source) RestoreToken() string { return "" }

// Close does nothing.
func (*Source) Close() error { return nil }
