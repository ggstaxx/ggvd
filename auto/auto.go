// Package auto makes the encoder and the decoder that the machine has:
// what an application asks for when it does not care which.
//
// It brings every backend of ggvd into the program. An application that
// wants one of them, or an order of its own, calls the backends.
package auto

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/h264"
	"github.com/ggstaxx/ggvd/openh264"
	"github.com/ggstaxx/ggvd/vaapi"
	"github.com/ggstaxx/ggvd/videotoolbox"
	"github.com/ggstaxx/ggvd/vpx"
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
	// Reorder says that the stream has pictures in another order than
	// they are shown in, as many files do and calls do not. The
	// processor decodes it, as the decoders on the GPU here take no such
	// stream, and no picture is lost in finding that out.
	Reorder bool
}

// NewDecoder makes a decoder for a codec: on the GPU, or on the
// processor when the GPU has none. The error wraps ggvd.ErrUnavailable
// when the machine has neither.
//
// A GPU decodes less than the codec has. When a stream turns out to be
// one that it does not decode, the decoder goes on with the processor
// from the next key frame, which it asks for with ggvd.ErrKeyFrameNeeded,
// and comes back to the GPU at the key frame of a stream with other
// parameters, as one of another size. A stream that the processor does
// not decode either is refused with ggvd.ErrUnsupported, once two of
// its key frames have failed.
//
// VP8 and VP9 are decoded on the processor, with libvpx.
//
// What it makes is a ggvd.Flusher when it may hold pictures back.
func NewDecoder(codec ggvd.Codec, o DecoderOptions) (ggvd.Decoder, error) {
	switch codec {
	case ggvd.H264:
	case ggvd.VP8, ggvd.VP9:
		d, err := vpx.NewDecoder(codec, vpx.DecoderOptions{})
		if err != nil {
			return nil, err
		}
		return d, nil
	default:
		return nil, fmt.Errorf("auto: %w: no decoder for %v", ggvd.ErrUnavailable, codec)
	}
	if o.Reorder {
		d, err := openh264.NewDecoder(openh264.DecoderOptions{Reorder: true})
		if err != nil {
			return nil, err
		}
		return d, nil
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

// decoder decodes on the GPU, and on the processor the streams that the
// GPU refuses.
type decoder struct {
	hard ggvd.Decoder
	// soft is the decoder of the processor while a stream is with it.
	soft ggvd.Decoder
	// wait says that the processor has not had a key frame yet.
	wait bool
	// refused are the sequence parameters of the stream that the GPU
	// refused, and why: it is asked again when a key frame brings
	// others. sps are those of the last key frame.
	sps, refused []byte
	why          error
	// failed counts the key frames in a row that the processor did not
	// decode either. The first may be damage; after the second the
	// stream is one that nothing here decodes.
	failed int
}

func (d *decoder) Decode(packet ggvd.Packet) (*ggvd.Frame, error) {
	key := h264.IsKey(packet.Data)
	if key {
		if sps, _ := h264.ParameterSets(packet.Data); sps != nil {
			d.sps = append(d.sps[:0], sps...)
		}
		if d.soft != nil && !bytes.Equal(d.sps, d.refused) {
			// Another stream than the one that was refused: the GPU
			// is asked again.
			d.soft.Close()
			d.soft, d.failed = nil, 0
		}
	}
	if d.soft == nil {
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
		d.soft, d.wait, d.why = soft, true, err
		d.refused = append(d.refused[:0], d.sps...)
	}
	if d.wait {
		if !key {
			return nil, d.missing()
		}
		d.wait = false
	}
	f, err := d.soft.Decode(packet)
	switch {
	case err == nil:
		if key {
			d.failed = 0
		}
	case key:
		// A key frame refers to nothing, so what is wrong with it is
		// in itself.
		d.failed++
		d.wait = true
		return nil, d.missing()
	case d.failed > 1:
		return nil, d.missing()
	}
	return f, err
}

// missing is the error for a packet that the processor does not decode:
// a request for a key frame, until two key frames in a row were not
// decoded either. Then the stream is one that neither decoder takes,
// and another key frame of it would not help.
func (d *decoder) missing() error {
	if d.failed > 1 {
		return fmt.Errorf("auto: %w: neither the GPU nor the processor decodes this stream: %w", ggvd.ErrUnsupported, d.why)
	}
	return fmt.Errorf("auto: %w", ggvd.ErrKeyFrameNeeded)
}

// Flush is for the processor's decoder: the one on the GPU holds nothing
// back.
func (d *decoder) Flush() (*ggvd.Frame, error) {
	if f, ok := d.soft.(ggvd.Flusher); ok {
		return f.Flush()
	}
	return nil, nil
}

func (d *decoder) Close() error {
	if d.soft != nil {
		d.soft.Close()
	}
	return d.hard.Close()
}
