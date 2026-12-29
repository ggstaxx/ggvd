//go:build !darwin || ios || !(amd64 || arm64)

package videotoolbox

import (
	"fmt"

	"github.com/ggstaxx/ggvd"
)

var errNotMac = fmt.Errorf("videotoolbox: %w: VideoToolbox is an interface of macOS", ggvd.ErrUnavailable)

// Encoder is an encoder of VideoToolbox.
type Encoder struct{}

// Decoder is a decoder of VideoToolbox.
type Decoder struct{}

var (
	_ ggvd.Encoder = (*Encoder)(nil)
	_ ggvd.Decoder = (*Decoder)(nil)
)

// NewEncoder fails: there is no VideoToolbox here.
func NewEncoder(ggvd.EncoderConfig, EncoderOptions) (*Encoder, error) { return nil, errNotMac }

// NewDecoder fails: there is no VideoToolbox here.
func NewDecoder(DecoderOptions) (*Decoder, error) { return nil, errNotMac }

// Encode fails.
func (*Encoder) Encode(*ggvd.Frame) (ggvd.Packet, error) { return ggvd.Packet{}, errNotMac }

// SetBitrate fails.
func (*Encoder) SetBitrate(int) error { return errNotMac }

// ForceKeyFrame does nothing.
func (*Encoder) ForceKeyFrame() {}

// Hardware reports false.
func (*Encoder) Hardware() bool { return false }

// Name is empty.
func (*Encoder) Name() string { return "" }

// Close does nothing.
func (*Encoder) Close() error { return nil }

// Decode fails.
func (*Decoder) Decode(ggvd.Packet) (*ggvd.Frame, error) { return nil, errNotMac }

// Hardware reports false.
func (*Decoder) Hardware() bool { return false }

// Close does nothing.
func (*Decoder) Close() error { return nil }
