// Package auto makes the encoder and the decoder that the machine has:
// what an application asks for when it does not care which.
//
// It brings every backend of ggvd into the program. An application that
// wants one of them, or an order of its own, calls the backends.
package auto

import (
	"errors"
	"fmt"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
)

// NewEncoder makes an encoder on the GPU, or on the processor when the
// GPU has none. The error wraps ggvd.ErrUnavailable when the machine has
// neither, and says why each was not there.
func NewEncoder(cfg ggvd.EncoderConfig) (ggvd.Encoder, error) {
	if cfg.Codec != ggvd.H264 {
		return nil, fmt.Errorf("auto: %w: no encoder but for H.264", ggvd.ErrUnavailable)
	}
	hard, err := vaapi.NewEncoder(cfg, vaapi.EncoderOptions{Profile: vaapi.High})
	if err == nil {
		return hard, nil
	}
	soft, softErr := openh264.NewEncoder(cfg, openh264.EncoderOptions{})
	if softErr == nil {
		return soft, nil
	}
	return nil, errors.Join(err, softErr)
}

// NewDecoder makes a decoder for a codec. The error wraps
// ggvd.ErrUnavailable when the machine has none.
func NewDecoder(codec ggvd.Codec) (ggvd.Decoder, error) {
	if codec != ggvd.H264 {
		return nil, fmt.Errorf("auto: %w: no decoder but for H.264", ggvd.ErrUnavailable)
	}
	return openh264.NewDecoder(openh264.DecoderOptions{})
}
