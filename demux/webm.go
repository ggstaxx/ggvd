package demux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"time"

	"github.com/ggstaxx/ggvd"
)

// The elements of Matroska (RFC 9559) that are read here.
const (
	idSegment     = 0x18538067
	idSeekHead    = 0x114d9b74
	idSeek        = 0x4dbb
	idSeekID      = 0x53ab
	idSeekPos     = 0x53ac
	idInfo        = 0x1549a966
	idScale       = 0x2ad7b1
	idDuration    = 0x4489
	idTracks      = 0x1654ae6b
	idTrackEntry  = 0xae
	idTrackNumber = 0xd7
	idTrackType   = 0x83
	idCodecID     = 0x86
	idCodecConfig = 0x63a2
	idEncodings   = 0x6d80
	idFrameTime   = 0x23e383
	idVideo       = 0xe0
	idWidth       = 0xb0
	idHeight      = 0xba
	idProjection  = 0x7670
	idRoll        = 0x7675
	idAudio       = 0xe1
	idSampleRate  = 0xb5
	idChannels    = 0x9f
	idCues        = 0x1c53bb6b
	idCuePoint    = 0xbb
	idCueTime     = 0xb3
	idCuePlaces   = 0xb7
	idCueTrack    = 0xf7
	idCueCluster  = 0xf1
	idCluster     = 0x1f43b675
	idTime        = 0xe7
	idSimpleBlock = 0xa3
	idBlockGroup  = 0xa0
	idBlock       = 0xa1
	idReference   = 0xfb
	idBlockLength = 0x9b
)

// webm is a Matroska file, of which WebM is a kind.
type webm struct {
	in    io.ReaderAt
	size  int64
	scale int64 // nanoseconds in a tick
	whole time.Duration
	all   []*webmTrack
	// base is where the segment begins, from which places are counted,
	// and first where its first cluster does.
	base, first int64
	cues        []cue
}

type webmTrack struct {
	Track
	frame time.Duration // how long a packet is, when the file says
	avc   int           // the bytes of the length before each NAL unit
	sets  []byte
	plain bool // whether the packets are as the codec has them
}

// cue is a place to begin from: a cluster with a key frame of a track.
type cue struct {
	at      time.Duration
	track   int
	cluster int64
}

// element is the head of an element: what it is, and where its body is. One
// whose length is not known ends where the next of its kind begins.
type element struct {
	id        uint32
	body, end int64
	open      bool
}

// vint reads a number of EBML: how many bytes it has is in its first.
func vint(b []byte, marker bool) (v uint64, n int, unknown bool) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, false
	}
	n = 1
	for mask := byte(0x80); b[0]&mask == 0; mask >>= 1 {
		n++
	}
	if len(b) < n {
		return 0, 0, false
	}
	v = uint64(b[0])
	if !marker {
		v &= 1<<(8-n) - 1
	}
	for _, x := range b[1:n] {
		v = v<<8 | uint64(x)
	}
	return v, n, !marker && v == 1<<(7*n)-1
}

// elementIn reads the head of an element at the start of b.
func elementIn(b []byte) (id uint32, size int64, head int, unknown bool, ok bool) {
	v, n, _ := vint(b, true)
	if n == 0 || n > 4 {
		return 0, 0, 0, false, false
	}
	length, k, unknown := vint(b[n:], false)
	if k == 0 {
		return 0, 0, 0, false, false
	}
	return uint32(v), int64(length), n + k, unknown, true
}

// at is the element at a place in the file.
func (w *webm) at(at int64) (element, error) {
	if at >= w.size {
		return element{}, io.EOF
	}
	var b [12]byte
	n := min(int64(len(b)), w.size-at)
	if _, err := readAt(w.in, b[:n], at); err != nil {
		return element{}, err
	}
	id, size, head, unknown, ok := elementIn(b[:n])
	if !ok {
		return element{}, ErrFormat
	}
	e := element{id: id, body: at + int64(head), open: unknown}
	if e.end = e.body + size; unknown || e.end < 0 || e.end > w.size {
		e.end = w.size
	}
	return e, nil
}

// children goes through the elements in b.
func children(b []byte, yield func(id uint32, body []byte)) {
	for len(b) > 0 {
		id, size, head, unknown, ok := elementIn(b)
		if !ok {
			return
		}
		b = b[head:]
		if unknown || size > int64(len(b)) {
			size = int64(len(b))
		}
		yield(id, b[:size])
		b = b[size:]
	}
}

func uintOf(b []byte) uint64 {
	var v uint64
	for _, x := range b[:min(len(b), 8)] {
		v = v<<8 | uint64(x)
	}
	return v
}

func floatOf(b []byte) float64 {
	switch len(b) {
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	}
	return 0
}

// body is the body of an element, read whole.
func (w *webm) body(e element) ([]byte, error) {
	if e.end-e.body > maxIndex {
		return nil, fmt.Errorf("%w: an element of %d bytes", ErrFormat, e.end-e.body)
	}
	b := make([]byte, e.end-e.body)
	_, err := readAt(w.in, b, e.body)
	return b, err
}

func openWebM(in io.ReaderAt, size int64) (container, error) {
	w := &webm{in: in, size: size, scale: 1_000_000}
	at := int64(0)
	for w.base == 0 {
		e, err := w.at(at)
		if err != nil {
			return nil, fmt.Errorf("%w: no segment: %w", ErrFormat, err)
		}
		if at = e.end; e.id == idSegment {
			w.base = e.body
		}
	}
	var cues int64
	var ticks float64
	for at = w.base; w.first == 0; {
		e, err := w.at(at)
		if err != nil {
			break // a file may have no clusters
		}
		switch e.id {
		case idCluster:
			w.first = at
		case idInfo, idTracks, idSeekHead, idCues:
			b, err := w.body(e)
			if err != nil {
				return nil, err
			}
			switch e.id {
			case idInfo:
				children(b, func(id uint32, b []byte) {
					switch id {
					case idScale:
						w.scale = int64(max(uintOf(b), 1))
					case idDuration:
						ticks = floatOf(b)
					}
				})
			case idTracks:
				children(b, func(id uint32, b []byte) {
					if id == idTrackEntry {
						w.all = append(w.all, webmTrackOf(b))
					}
				})
			case idSeekHead:
				children(b, func(id uint32, b []byte) {
					if id != idSeek {
						return
					}
					var what, where uint64
					children(b, func(id uint32, b []byte) {
						switch id {
						case idSeekID:
							what = uintOf(b)
						case idSeekPos:
							where = uintOf(b)
						}
					})
					if what == idCues && where < uint64(size) {
						cues = w.base + int64(where)
					}
				})
			case idCues:
				w.index(b)
			}
		}
		at = e.end
	}
	if len(w.all) == 0 {
		return nil, fmt.Errorf("%w: no tracks", ErrFormat)
	}
	if w.cues == nil && cues > 0 {
		// Without them a seek looks through the file.
		if e, err := w.at(cues); err == nil && e.id == idCues && !e.open {
			if b, err := w.body(e); err == nil {
				w.index(b)
			}
		}
	}
	if d := ticks * float64(w.scale); d > 0 && d < math.MaxInt64 {
		w.whole = time.Duration(d)
	}
	for _, t := range w.all {
		t.Duration = w.whole
	}
	return w, nil
}

// webmTrackOf reads a track entry.
func webmTrackOf(b []byte) *webmTrack {
	t := &webmTrack{plain: true}
	kind := uint64(0)
	children(b, func(id uint32, b []byte) {
		switch id {
		case idTrackNumber:
			t.ID = int(uintOf(b))
		case idTrackType:
			kind = uintOf(b)
		case idCodecID:
			t.Codec = string(b)
		case idCodecConfig:
			t.Config = b
		case idFrameTime:
			t.frame = time.Duration(min(uintOf(b), uint64(time.Hour)))
		case idEncodings:
			// Packets that are packed or encrypted.
			t.plain = false
		case idVideo:
			children(b, func(id uint32, b []byte) {
				switch id {
				case idWidth:
					t.Width = int(uintOf(b))
				case idHeight:
					t.Height = int(uintOf(b))
				case idProjection:
					children(b, func(id uint32, b []byte) {
						if id == idRoll {
							// It is told the other way round.
							t.Rotation = ((-int(math.Round(floatOf(b)/90))*90)%360 + 360) % 360
						}
					})
				}
			})
		case idAudio:
			children(b, func(id uint32, b []byte) {
				switch id {
				case idSampleRate:
					t.SampleRate = int(floatOf(b))
				case idChannels:
					t.Channels = int(uintOf(b))
				}
			})
		}
	})
	switch kind {
	case 1:
		t.Kind = Video
	case 2:
		t.Kind = Audio
		t.Channels = max(t.Channels, 1)
	}
	names := map[string]string{
		"V_MPEG4/ISO/AVC": "h264", "V_MPEGH/ISO/HEVC": "hevc", "V_VP8": "vp8", "V_VP9": "vp9", "V_AV1": "av1",
		"A_OPUS": "opus", "A_VORBIS": "vorbis", "A_AAC": "aac", "A_MPEG/L3": "mp3", "A_FLAC": "flac",
	}
	if name, ok := names[t.Codec]; ok && t.plain {
		t.Codec = name
	}
	if t.Codec == "h264" {
		t.sets, t.avc = avcSets(t.Config)
		t.Config, t.Reorder = nil, true
	}
	return t
}

// index reads the cues.
func (w *webm) index(b []byte) {
	children(b, func(id uint32, b []byte) {
		if id != idCuePoint {
			return
		}
		var at time.Duration
		children(b, func(id uint32, b []byte) {
			switch id {
			case idCueTime:
				at = time.Duration(uintOf(b)) * time.Duration(w.scale)
			case idCuePlaces:
				c := cue{at: at, cluster: -1}
				children(b, func(id uint32, b []byte) {
					switch id {
					case idCueTrack:
						c.track = int(uintOf(b))
					case idCueCluster:
						c.cluster = w.base + int64(uintOf(b))
					}
				})
				if c.cluster >= w.base && c.cluster < w.size {
					w.cues = append(w.cues, c)
				}
			}
		})
	})
	sort.SliceStable(w.cues, func(i, j int) bool { return w.cues[i].at < w.cues[j].at })
}

func (w *webm) tracks() []Track {
	out := make([]Track, len(w.all))
	for i, t := range w.all {
		out[i] = t.Track
	}
	return out
}

func (w *webm) duration() time.Duration { return w.whole }

func (w *webm) reader(id int) Reader {
	for _, t := range w.all {
		if t.ID == id {
			r := &webmReader{w: w, t: t}
			r.from(w.first)
			return r
		}
	}
	return nil
}

// webmReader reads the packets of a track, going through the clusters. It
// reads the heads of the other tracks' blocks and nothing more of them.
type webmReader struct {
	w *webm
	t *webmTrack
	// at is where the next element is, and clock the time of the cluster
	// it is in.
	at    int64
	clock int64
	// group is where the block group ends that at is in.
	group int64
	// queue are the frames of a block that are still to be given, of which
	// it may have several. A block is given whole by block.
	queue []block
	nu    []byte
	raw   []byte
}

// block is where a frame is.
type block struct {
	at   int64
	size int64
	pts  time.Duration
	key  bool
}

func (r *webmReader) from(at int64) {
	r.at, r.clock, r.group, r.queue = at, 0, 0, r.queue[:0]
	if at <= 0 {
		r.at = r.w.size
	}
}

// next finds the next frame of the track.
func (r *webmReader) next() (block, error) {
	for len(r.queue) == 0 {
		start := r.at
		e, err := r.w.at(r.at)
		if err != nil {
			return block{}, err
		}
		switch e.id {
		case idCluster, idBlockGroup:
			// What is in it is next.
			r.at = e.body
			if e.id == idBlockGroup {
				r.group = e.end
			}
			continue
		case idTime:
			if e.end-e.body > 8 {
				return block{}, ErrFormat
			}
			var b [8]byte
			n := int(e.end - e.body)
			if _, err := readAt(r.w.in, b[:n], e.body); err != nil {
				return block{}, err
			}
			r.clock = int64(uintOf(b[:n]))
		case idSimpleBlock, idBlock:
			if err := r.block(e); err != nil {
				return block{}, err
			}
			if e.id == idBlock && len(r.queue) > 0 {
				r.reference(e.end)
			}
		}
		if e.open || e.end <= start {
			return block{}, ErrFormat
		}
		r.at = e.end
	}
	b := r.queue[0]
	r.queue = r.queue[1:]
	return b, nil
}

// reference finds whether the block of a group refers to another: it is a
// key frame when it does not.
func (r *webmReader) reference(at int64) {
	key := true
	for at < r.group {
		e, err := r.w.at(at)
		if err != nil || e.end <= at {
			break
		}
		if e.id == idReference {
			key = false
		}
		at = e.end
	}
	for i := range r.queue {
		r.queue[i].key = key
	}
}

// block reads the head of a block, and queues its frames if it is of the
// track.
func (r *webmReader) block(e element) error {
	r.queue = r.queue[:0]
	// The heads with the sizes of the frames may be as long as this.
	head := make([]byte, min(e.end-e.body, 16))
	if _, err := readAt(r.w.in, head, e.body); err != nil {
		return err
	}
	track, n, _ := vint(head, false)
	if n == 0 || len(head) < n+3 {
		return ErrFormat
	}
	if int(track) != r.t.ID {
		return nil
	}
	ticks := r.clock + int64(int16(binary.BigEndian.Uint16(head[n:])))
	flags := head[n+2]
	first := block{pts: time.Duration(ticks * r.w.scale), key: flags&0x80 != 0}
	at := e.body + int64(n) + 3
	lacing := flags >> 1 & 3
	if lacing == 0 {
		first.at, first.size = at, e.end-at
		r.queue = append(r.queue, first)
		return nil
	}
	// Several frames, whose number less one comes first.
	head = make([]byte, min(e.end-at, 1+256*8))
	if len(head) < 1 {
		return ErrFormat
	}
	if _, err := readAt(r.w.in, head, at); err != nil {
		return err
	}
	count, used := int(head[0])+1, 1
	sizes := make([]int64, count)
	room := e.end - at
	switch lacing {
	case 1: // of Xiph: the sum of bytes up to one that is not 255
		for i := range count - 1 {
			for {
				if used >= len(head) {
					return ErrFormat
				}
				v := head[used]
				used++
				sizes[i] += int64(v)
				if v != 255 {
					break
				}
			}
		}
	case 3: // of EBML: the first, and then how much more each is
		for i := range count - 1 {
			v, n, _ := vint(head[used:], false)
			if n == 0 {
				return ErrFormat
			}
			used += n
			if i == 0 {
				sizes[i] = int64(v)
			} else {
				sizes[i] = sizes[i-1] + int64(v) - (1<<(7*n-1) - 1)
			}
		}
	}
	room -= int64(used)
	if lacing == 2 {
		for i := range sizes {
			sizes[i] = room / int64(count)
		}
	} else {
		last := room
		for _, n := range sizes[:count-1] {
			last -= n
		}
		sizes[count-1] = last
	}
	at += int64(used)
	for i, n := range sizes {
		if n < 0 || at+n > e.end {
			return ErrFormat
		}
		b := first
		b.at, b.size = at, n
		b.pts += time.Duration(i) * r.t.frame
		r.queue = append(r.queue, b)
		at += n
	}
	return nil
}

func (r *webmReader) Next() (ggvd.Packet, error) {
	b, err := r.next()
	if err != nil {
		return ggvd.Packet{}, err
	}
	if b.size > maxPacket {
		return ggvd.Packet{}, fmt.Errorf("demux: a packet of %d bytes", b.size)
	}
	r.raw = sized(r.raw, int(b.size))
	if _, err := readAt(r.w.in, r.raw, b.at); err != nil {
		return ggvd.Packet{}, err
	}
	p := ggvd.Packet{Data: r.raw, PTS: b.pts, Key: b.key || r.t.Kind == Audio}
	if r.t.Codec == "h264" {
		r.nu = r.nu[:0]
		if b.key {
			r.nu = append(r.nu, r.t.sets...)
		}
		r.nu = annexB(r.nu, r.raw, r.t.avc)
		p.Data = r.nu
	}
	return p, nil
}

func (r *webmReader) Seek(to time.Duration) error {
	from := r.w.first
	for _, c := range r.w.cues {
		// The cues are of the pictures, mostly, and a cluster has the sound
		// of its time too: what begins a little before is not looked for.
		if c.at > to {
			break
		}
		if c.track == r.t.ID || r.t.Kind == Audio {
			from = c.cluster
		}
	}
	r.from(from)
	// From there on, the last that can be begun from.
	type place struct {
		at, clock, group int64
		queue            []block
	}
	here := func() place { return place{r.at, r.clock, r.group, append([]block(nil), r.queue...)} }
	best := here()
	for {
		b, err := r.next()
		if errors.Is(err, io.EOF) || err == nil && b.pts > to {
			break
		}
		if err != nil {
			return err
		}
		if b.key || r.t.Kind == Audio {
			best = here()
			best.queue = append([]block{b}, best.queue...)
		}
	}
	r.at, r.clock, r.group, r.queue = best.at, best.clock, best.group, best.queue
	return nil
}
