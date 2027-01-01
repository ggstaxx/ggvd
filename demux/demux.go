// Package demux reads the packets of video files: MP4, QuickTime (.mov),
// Matroska and WebM. The video of a file comes as the packets that the
// decoders of ggvd take, and its sound as the packets its codec has, for a
// decoder of sound such as the ones of ggau.
//
//	file, err := demux.Open(f, size)
//	for _, t := range file.Tracks() {
//		if t.Kind == demux.Video {
//			r := file.Reader(t.ID)
//			packet, err := r.Next() // io.EOF after the last
//		}
//	}
//
// Only what is asked for is read, and it is read by its place in the file,
// so a file that comes over a network can be played while it arrives.
package demux

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ggstaxx/ggvd"
)

// ErrFormat is what Open returns, wrapped, for a file that is none of those
// this package reads, or one that is damaged where it says what it holds.
var ErrFormat = errors.New("demux: not a video file that can be read")

// Kind is what a track holds.
type Kind uint8

const (
	// Other is a track of something else, as subtitles.
	Other Kind = iota
	Video
	Audio
)

// Track is one of the streams in a file.
type Track struct {
	ID   int
	Kind Kind
	// Codec is the name of the codec: "h264", "hevc", "vp8", "vp9",
	// "av1", "aac", "mp3", "opus", "vorbis", "flac", or else what the file
	// calls it.
	Codec string
	// Width and Height are the size of the pictures as they are coded, and
	// Rotation how many degrees to turn them clockwise to show them: 0,
	// 90, 180 or 270. A phone held upright writes files that are turned.
	Width, Height int
	Rotation      int
	// SampleRate and Channels are of a track of sound.
	SampleRate, Channels int
	// Config is what the codec needs before the first packet, as the file
	// has it: the AudioSpecificConfig of AAC, the OpusHead of Opus, the
	// three headers of Vorbis in the lacing of Xiph. The packets of H.264
	// have theirs in them.
	Config []byte
	// Duration is the length of the track, or 0 when the file does not say.
	Duration time.Duration
	// Reorder says that pictures may come in another order than they are
	// shown in.
	Reorder bool
}

// VideoCodec is the codec of a track for a decoder of ggvd, and whether it
// is one that ggvd knows.
func (t Track) VideoCodec() (ggvd.Codec, bool) {
	switch t.Codec {
	case "h264":
		return ggvd.H264, true
	case "vp8":
		return ggvd.VP8, true
	case "vp9":
		return ggvd.VP9, true
	}
	return 0, false
}

// container is a kind of file.
type container interface {
	tracks() []Track
	duration() time.Duration
	reader(track int) Reader
}

// Reader gives the packets of one track in the order they are to be
// decoded in. It is used from one goroutine at a time, and apart from the
// other readers of its file.
type Reader interface {
	// Next is the next packet, or io.EOF after the last. Its data is the
	// reader's, and stays as it is until the next call. PTS is the time at
	// which it is shown or heard.
	Next() (ggvd.Packet, error)
	// Seek goes to the last packet at or before t that can be decoded
	// without the ones before it, or to the first packet.
	Seek(t time.Duration) error
}

// File is an open file.
type File struct{ c container }

// Open reads what a file of size bytes holds. The reader is used for as
// long as the file is, by every Reader of it, so it takes calls from
// several goroutines at once, as io.ReaderAt says.
func Open(r io.ReaderAt, size int64) (*File, error) {
	var head [12]byte
	if _, err := readAt(r, head[:], 0); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFormat, err)
	}
	var c container
	var err error
	switch {
	case string(head[:4]) == "\x1a\x45\xdf\xa3":
		c, err = openWebM(r, size)
	case isMP4(string(head[4:8])):
		c, err = openMP4(r, size)
	default:
		return nil, ErrFormat
	}
	if err != nil {
		return nil, err
	}
	return &File{c}, nil
}

// Tracks are the tracks of the file.
func (f *File) Tracks() []Track { return f.c.tracks() }

// Duration is the length of the file, or 0 when it does not say.
func (f *File) Duration() time.Duration { return f.c.duration() }

// Reader reads the packets of a track from its start, or is nil when there
// is no such track.
func (f *File) Reader(track int) Reader { return f.c.reader(track) }

// First is the first track of a kind, and whether there is one.
func (f *File) First(kind Kind) (Track, bool) {
	for _, t := range f.c.tracks() {
		if t.Kind == kind {
			return t, true
		}
	}
	return Track{}, false
}

// readAt fills b from the file, and is an error when it cannot.
func readAt(r io.ReaderAt, b []byte, at int64) (int, error) {
	n, err := r.ReadAt(b, at)
	if n == len(b) {
		return n, nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// ticks is a count of parts of a second as a time.
func ticks(n int64, perSecond uint32) time.Duration {
	if perSecond == 0 {
		return 0
	}
	p := int64(perSecond)
	return time.Duration(n/p)*time.Second + time.Duration(n%p)*time.Second/time.Duration(p)
}

const (
	// maxIndex is the size of the largest index that is read whole.
	maxIndex = 128 << 20
	// maxPacket is the size of the largest packet.
	maxPacket = 64 << 20
	// maxPackets is how many packets a track may have.
	maxPackets = 1 << 24
)
