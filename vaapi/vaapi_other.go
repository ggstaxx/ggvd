//go:build !linux

package vaapi

import (
	"fmt"

	"github.com/ggstaxx/ggvd"
)

// Encoder is a VA-API encoder, which there is none of on this system.
type Encoder struct{}

var _ ggvd.Encoder = (*Encoder)(nil)

var errNoVAAPI = fmt.Errorf("vaapi: %w: VA-API is a Linux interface", ggvd.ErrUnavailable)

// NewEncoder fails: there is no VA-API here.
func NewEncoder(ggvd.EncoderConfig, EncoderOptions) (*Encoder, error) { return nil, errNoVAAPI }

// Encode fails.
func (*Encoder) Encode(*ggvd.Frame) (ggvd.Packet, error) { return ggvd.Packet{}, errNoVAAPI }

// SetBitrate fails.
func (*Encoder) SetBitrate(int) error { return errNoVAAPI }

// ForceKeyFrame does nothing.
func (*Encoder) ForceKeyFrame() {}

// Close does nothing.
func (*Encoder) Close() error { return nil }

// Decoder is a VA-API decoder, which there is none of on this system.
type Decoder struct{}

var _ ggvd.Decoder = (*Decoder)(nil)

// NewDecoder fails: there is no VA-API here.
func NewDecoder(DecoderOptions) (*Decoder, error) { return nil, errNoVAAPI }

// Decode fails.
func (*Decoder) Decode(ggvd.Packet) (*ggvd.Frame, error) { return nil, errNoVAAPI }

// Close does nothing.
func (*Decoder) Close() error { return nil }
