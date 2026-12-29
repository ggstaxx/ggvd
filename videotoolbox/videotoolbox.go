// Package videotoolbox encodes and decodes H.264 through VideoToolbox,
// the video interface of macOS, without cgo. A Mac encodes and decodes
// on its GPU, or on its media engine; where it has neither, as some
// virtual machines, VideoToolbox does the same work on the processor.
// Elsewhere every function returns an error that wraps
// ggvd.ErrUnavailable.
//
// The encoder is made for real time: a packet for each frame before
// Encode returns, no picture out of order, and a bitrate that SetBitrate
// changes. It takes the frames of package sckit as they are, without a
// copy.
package videotoolbox

// Profile is a profile of H.264: how much of the codec a stream uses.
type Profile uint8

const (
	// High codes best, and every Mac, phone and browser decodes it. It
	// is the zero value.
	High Profile = iota
	// Main is between the two.
	Main
	// ConstrainedBaseline is what every decoder of H.264 takes, WebRTC
	// among them.
	ConstrainedBaseline
)

// EncoderOptions are the settings of an encoder that are this package's
// own.
type EncoderOptions struct {
	Profile Profile
	// Software has the processor encode, where a GPU would.
	Software bool
	// RequireHardware fails where no GPU or media engine encodes,
	// instead of encoding on the processor.
	RequireHardware bool
	// LowLatency asks for the rate control that macOS has for calls,
	// from macOS 11.3: it holds the bitrate more tightly, and may be
	// done by another encoder of the system than without it.
	LowLatency bool
	// Limit holds the encoder to one and a half times the bitrate in
	// any second, where it otherwise aims at the bitrate over a longer
	// time and may be far over it for pictures that are hard to code.
	// An encoder may leave frames out to keep to it.
	Limit bool
}

// DecoderOptions are the settings of a decoder.
type DecoderOptions struct {
	// MaxWidth and MaxHeight are the largest picture that is decoded,
	// 3840x2160 when they are zero. A stream of larger ones is refused
	// as unsupported.
	MaxWidth, MaxHeight int
	// Software has the processor decode, where a GPU would.
	Software bool
	// RequireHardware fails for a stream that no GPU or media engine
	// decodes, instead of decoding on the processor.
	RequireHardware bool
}
