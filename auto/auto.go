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
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
	"github.com/ggstaxx/ggvd/videotoolbox"
)

// NewEncoder makes an encoder on the GPU, through VA-API on Linux and
// VideoToolbox on macOS, or on the processor when the GPU has none. The error wraps ggvd.ErrUnavailable when the machine has
// neither, and says why each was not there.
func NewEncoder(cfg ggvd.EncoderConfig) (ggvd.Encoder, error) {
	if cfg.Codec != ggvd.H264 {
		return nil, fmt.Errorf("auto: %w: no encoder but for H.264", ggvd.ErrUnavailable)
	}
	hard, err := vaapi.NewEncoder(cfg, vaapi.EncoderOptions{Profile: vaapi.High})
	if err == nil {
		return hard, nil
	}
	mac, macErr := videotoolbox.NewEncoder(cfg, videotoolbox.EncoderOptions{})
	if macErr == nil {
		return mac, nil
	}
	soft, softErr := openh264.NewEncoder(cfg, openh264.EncoderOptions{})
	if softErr == nil {
		return soft, nil
	}
	return nil, errors.Join(err, macErr, softErr)
}

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// DMABuf asks for frames in GPU memory where the decoder is on the
	// GPU and can give them, as vaapi.DecoderOptions says. Other frames
	// come in CPU memory.
	DMABuf bool
	// MaxWidth and MaxHeight are the largest picture that the GPU
	// decodes, 3840x2160 when they are zero, as the options of vaapi
	// and videotoolbox say. A larger one goes to the processor.
	MaxWidth, MaxHeight int
}

// NewDecoder makes a decoder for a codec: on the GPU, or on the
// processor when the GPU has none. The error wraps ggvd.ErrUnavailable
// when the machine has neither.
//
// A GPU decodes less than the codec has. When a stream turns out to be
// one that it does not decode, the decoder goes on with the processor
// from the next key frame, which it asks for with ggvd.ErrKeyFrameNeeded.
func NewDecoder(codec ggvd.Codec, o DecoderOptions) (ggvd.Decoder, error) {
	if codec != ggvd.H264 {
		return nil, fmt.Errorf("auto: %w: no decoder but for H.264", ggvd.ErrUnavailable)
	}
	hard, err := vaapi.NewDecoder(vaapi.DecoderOptions{DMABuf: o.DMABuf, MaxWidth: o.MaxWidth, MaxHeight: o.MaxHeight})
	if err == nil {
		return &decoder{hard: hard}, nil
	}
	mac, macErr := videotoolbox.NewDecoder(videotoolbox.DecoderOptions{MaxWidth: o.MaxWidth, MaxHeight: o.MaxHeight})
	if macErr == nil {
		return &decoder{hard: mac}, nil
	}
	soft, softErr := openh264.NewDecoder(openh264.DecoderOptions{})
	if softErr == nil {
		return soft, nil
	}
	return nil, errors.Join(err, macErr, softErr)
}

// decoder decodes on the GPU until a stream needs the processor.
type decoder struct {
	hard ggvd.Decoder
	soft ggvd.Decoder
	// wait says that the processor has not had a key frame yet.
	wait bool
}

func (d *decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	if d.hard != nil {
		f, err := d.hard.Decode(packet)
		if !errors.Is(err, ggvd.ErrUnsupported) {
			return f, err
		}
		// What a GPU refuses is what a call does not send, a stream
		// with pictures out of order among it.
		soft, softErr := openh264.NewDecoder(openh264.DecoderOptions{Reorder: true})
		if softErr != nil {
			// Nothing else decodes it either.
			return nil, errors.Join(err, softErr)
		}
		d.hard.Close()
		d.hard, d.soft, d.wait = nil, soft, true
	}
	if d.wait {
		if !h264.IsKey(packet.Data) {
			return nil, fmt.Errorf("auto: %w", ggvd.ErrKeyFrameNeeded)
		}
		d.wait = false
	}
	return d.soft.Decode(packet)
}

func (d *decoder) Close() error {
	if d.hard != nil {
		return d.hard.Close()
	}
	return d.soft.Close()
}
