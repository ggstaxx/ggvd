package ggvd

import (
	"errors"
	"time"
)

// Codec names a way of coding video.
type Codec uint8

const (
	// H264 is H.264, or AVC, and the zero value.
	H264 Codec = iota
	// VP8 and VP9 are the codecs of WebM files. They are decoded here, and
	// not encoded.
	VP8
	VP9
)

func (c Codec) String() string {
	switch c {
	case H264:
		return "H.264"
	case VP8:
		return "VP8"
	case VP9:
		return "VP9"
	}
	return "unknown codec"
}

// Content says what kind of picture a stream carries, for an encoder
// that can make use of it.
type Content uint8

const (
	// ContentScreen is a screen or a window: sharp edges, text, long
	// spells without change. It is the zero value.
	ContentScreen Content = iota
	// ContentCamera is a camera, or film.
	ContentCamera
)

// EncoderConfig is what an [Encoder] is made with. Every encoder here
// codes for a call: a packet for each frame at once, and no picture that
// refers to a later one.
type EncoderConfig struct {
	Codec Codec
	// Width and Height are the size of the frames, in pixels.
	Width, Height int
	// FrameRate is the number of frames a second the stream is expected
	// to have, which the bitrate is spread over. Zero means 30. Frames
	// may come slower or faster: their PTS says when.
	FrameRate int
	// Bitrate is the number of bits a second to aim at. Zero lets the
	// encoder choose one for the size and the frame rate.
	Bitrate int
	// KeyInterval is the number of frames from one key frame to the
	// next. Zero means that there is a key frame at the start and when
	// ForceKeyFrame asks for one, and no other: what a call wants, where
	// the far end asks for a key frame when it has lost one.
	KeyInterval int
	Content     Content
}

// DefaultBitrate is the bitrate an encoder aims at when its config names
// none: enough for a screen of the size to stay sharp while it moves.
func DefaultBitrate(width, height, frameRate int) int {
	if frameRate <= 0 {
		frameRate = 30
	}
	return max(300_000, width*height*frameRate/15)
}

// Packet is one coded picture: all of it, and nothing of another.
//
// For H.264, Data is an access unit in the byte stream format of Annex B:
// NAL units, each after a start code. A key frame has the parameter sets
// before it, so a stream can be joined at any key frame. That is the form
// RTP payloaders take, and h264.Units walks the units of one. The RTP
// time of the packet is its PTS in units of 1/90000 of a second. For VP8
// and VP9 it is a frame, or a superframe, as WebM files have them.
type Packet struct {
	Data []byte
	// PTS is the PTS of the frame the packet was coded from.
	PTS time.Duration
	// Key says that the packet can be decoded without the ones before
	// it.
	Key bool
}

// Encoder turns frames into packets. It is used from one goroutine at a
// time, but for SetBitrate and ForceKeyFrame, which may be called from
// any.
type Encoder interface {
	// Encode codes the frame and returns its packet. The frame is of
	// the size the encoder was made with, in CPU memory, in any format
	// of this package; an encoder may take frames in GPU memory as
	// well. It is not kept. The data of the packet is the encoder's, and
	// stays as it is until the next call.
	//
	// A packet without data means that the encoder left the frame out
	// to hold the bitrate, and there is nothing to send for it.
	Encode(frame *Frame) (Packet, error)
	// SetBitrate changes the bitrate aimed at, from the next frame on.
	SetBitrate(bitsPerSecond int) error
	// ForceKeyFrame makes the next frame a key frame.
	ForceKeyFrame()
	// Close frees the encoder.
	Close() error
}

// Decoder turns packets into frames.
type Decoder interface {
	// Decode decodes a packet and lends the frame it holds: the caller
	// releases it. The frame is nil when the packet has no picture, as
	// one of parameter sets alone. The data of the packet is not kept.
	//
	// When a packet cannot be decoded because one before it was lost
	// or damaged, the error is ErrKeyFrameNeeded, and so are the errors
	// of the packets after it until a key frame comes.
	Decode(packet Packet) (*Frame, error)
	// Close frees the decoder. Frames still lent are to be released
	// before it.
	Close() error
}

// Flusher is a [Decoder] that may hold pictures back, as one of a stream
// that has them out of order does.
type Flusher interface {
	// Flush lends the next of the pictures held back, after the last
	// packet of a stream, or nil when there are no more. After that the
	// decoder takes a key frame.
	Flush() (*Frame, error)
}

// ErrKeyFrameNeeded is what [Decoder.Decode] returns, wrapped, for a
// packet it cannot decode before the next key frame. The application asks
// the sender for one.
var ErrKeyFrameNeeded = errors.New("ggvd: a key frame is needed")

// ErrUnsupported is what [Decoder.Decode] returns, wrapped, for a stream
// that is valid and that the decoder does not decode, as one of a profile
// that a GPU lacks. Another decoder may decode it, from a key frame on.
var ErrUnsupported = errors.New("ggvd: the stream is not supported")
