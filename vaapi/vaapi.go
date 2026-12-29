// Package vaapi encodes H.264 on the GPU through VA-API, the video
// interface of Intel and AMD graphics on Linux, with libva loaded at run
// time.
//
// The encoder is made for real time: one packet for each frame, one
// reference picture, no picture out of order, and a bitrate the driver
// holds and SetBitrate changes. A frame takes a few milliseconds and
// almost none of the processor.
//
// It needs libva.so.2 and libva-drm.so.2, a driver for the GPU (Intel's
// intel-media-driver, or Mesa for AMD), and leave to open a render node
// under /dev/dri. NewEncoder returns an error that wraps
// ggvd.ErrUnavailable when any of them is missing, or when the driver
// has no H.264 encoder that holds a bitrate: the caller then encodes on
// the processor.
package vaapi

// EncoderOptions are the settings of an encoder that are this package's
// own.
type EncoderOptions struct {
	// Device is the render node to encode on, such as
	// "/dev/dri/renderD128". Empty tries each in turn.
	Device  string
	Profile Profile
	// ConvertOnCPU has frames of red, green and blue converted to the
	// encoder's format on the processor, and not by the GPU as they are
	// when the device has a video processor.
	ConvertOnCPU bool
}

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// Device is the render node to decode on, as in EncoderOptions.
	Device string
	// MaxWidth and MaxHeight are the largest picture that is decoded,
	// 3840x2160 when they are zero. The stream says how large its
	// pictures are, and each one takes that much GPU memory many times
	// over: a stream of larger ones is refused as unsupported.
	MaxWidth, MaxHeight int
}
