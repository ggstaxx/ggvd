package demux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"sort"
	"sync"
	"time"

	"github.com/ggstaxx/ggvd"
)

// mp4 is a file of the ISO base media format (ISO 14496-12), or the
// QuickTime format it was made from. Its samples are listed in an index,
// or, when it is fragmented, in the head of each fragment: those are read
// as they are needed.
type mp4 struct {
	in    io.ReaderAt
	size  int64
	all   []*mp4Track
	whole time.Duration

	// mu guards what follows, and the samples of fragmented tracks.
	mu sync.Mutex
	// fragmented says that fragments follow the index, the next of them at
	// next. bad is why there are no more, when it is not for the end.
	fragmented bool
	next       int64
	bad        error
}

// mp4Track is a track and its samples.
type mp4Track struct {
	Track
	scale   uint32
	shift   int64 // what the first edit takes off the times, in ticks
	samples []sample
	prefix  int    // the bytes of the length before each NAL unit
	sets    []byte // the parameter sets in Annex B

	// What the samples of fragments are when they do not say.
	defaultTicks, defaultSize, defaultFlags uint32
	clock                                   int64 // the time after the last fragment
}

// sample is where a packet is.
type sample struct {
	at       int64
	size     uint32
	key      bool
	dts, pts int64
}

func isMP4(kind string) bool {
	switch kind {
	case "ftyp", "moov", "mdat", "wide", "free", "skip", "pnot", "styp":
		return true
	}
	return false
}

// box is a part of a file, or of another box.
type box struct {
	kind string
	body []byte
}

// boxes goes through the boxes in b. What is damaged ends it.
func boxes(b []byte) iter.Seq[box] {
	return func(yield func(box) bool) {
		for len(b) >= 8 {
			size, head := uint64(binary.BigEndian.Uint32(b)), uint64(8)
			switch size {
			case 0:
				size = uint64(len(b))
			case 1:
				if len(b) < 16 {
					return
				}
				size, head = binary.BigEndian.Uint64(b[8:]), 16
			}
			if size < head || size > uint64(len(b)) || !yield(box{string(b[4:8]), b[head:size]}) {
				return
			}
			b = b[size:]
		}
	}
}

// find is the body of the first box of a kind in b, going down a path.
func find(b []byte, path ...string) []byte {
	for _, kind := range path {
		var in []byte
		for x := range boxes(b) {
			if x.kind == kind {
				in = x.body
				break
			}
		}
		if in == nil {
			return nil
		}
		b = in
	}
	return b
}

// top is the head of a box that is not in another.
func (m *mp4) top(at int64) (kind string, body, end int64, err error) {
	if at+8 > m.size {
		return "", 0, 0, io.EOF
	}
	var b [16]byte
	if _, err := readAt(m.in, b[:8], at); err != nil {
		return "", 0, 0, err
	}
	size, head := int64(binary.BigEndian.Uint32(b[:])), int64(8)
	switch size {
	case 0:
		size = m.size - at
	case 1:
		if _, err := readAt(m.in, b[8:], at+8); err != nil {
			return "", 0, 0, err
		}
		size, head = int64(binary.BigEndian.Uint64(b[8:])), 16
	}
	if size < head || size > 1<<62 {
		return "", 0, 0, ErrFormat
	}
	return string(b[4:8]), at + head, at + size, nil
}

func openMP4(in io.ReaderAt, size int64) (container, error) {
	m := &mp4{in: in, size: size}
	for at, n := int64(0), 0; ; n++ {
		kind, body, end, err := m.top(at)
		if err != nil || n > 1<<16 {
			return nil, fmt.Errorf("%w: no index: %w", ErrFormat, cmpErr(err, io.EOF))
		}
		if kind != "moov" {
			at = end
			continue
		}
		if end > m.size || end-body > maxIndex {
			return nil, fmt.Errorf("%w: an index of %d bytes", ErrFormat, end-body)
		}
		moov := make([]byte, end-body)
		if _, err := readAt(in, moov, body); err != nil {
			return nil, err
		}
		m.next = end
		return m, m.index(moov)
	}
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// index reads the moov box.
func (m *mp4) index(moov []byte) error {
	scale, length := mediaTime(find(moov, "mvhd"))
	m.whole = ticks(length, scale)
	for x := range boxes(moov) {
		if x.kind != "trak" {
			continue
		}
		t, err := m.track(x.body, scale)
		if err != nil {
			return err
		}
		m.all = append(m.all, t)
	}
	if mvex := find(moov, "mvex"); mvex != nil {
		m.fragmented = true
		if b := find(mvex, "mehd"); len(b) >= 8 && m.whole == 0 {
			if b[0] == 1 && len(b) >= 12 {
				m.whole = ticks(int64(binary.BigEndian.Uint64(b[4:])), scale)
			} else {
				m.whole = ticks(int64(binary.BigEndian.Uint32(b[4:])), scale)
			}
		}
		for x := range boxes(mvex) {
			if x.kind != "trex" || len(x.body) < 24 {
				continue
			}
			if t := m.byID(int(binary.BigEndian.Uint32(x.body[4:]))); t != nil {
				t.defaultTicks = binary.BigEndian.Uint32(x.body[12:])
				t.defaultSize = binary.BigEndian.Uint32(x.body[16:])
				t.defaultFlags = binary.BigEndian.Uint32(x.body[20:])
			}
		}
		if m.whole == 0 {
			m.whole = m.last()
		}
		// What is in the first fragment tells more of the tracks, as
		// whether pictures are out of order.
		_ = m.more()
	}
	for _, t := range m.all {
		for i := range t.samples {
			if t.samples[i].pts != t.samples[i].dts {
				t.Reorder = true
				break
			}
		}
		if t.Duration == 0 {
			t.Duration = m.whole
		}
		m.whole = max(m.whole, t.Duration)
	}
	if len(m.all) == 0 {
		return fmt.Errorf("%w: no tracks", ErrFormat)
	}
	return nil
}

func (m *mp4) byID(id int) *mp4Track {
	for _, t := range m.all {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// mediaTime reads how many ticks a second has, and how many there are,
// from a mvhd or a mdhd box.
func mediaTime(b []byte) (scale uint32, length int64) {
	switch {
	case len(b) >= 32 && b[0] == 1:
		return binary.BigEndian.Uint32(b[20:]), known(binary.BigEndian.Uint64(b[24:]), ^uint64(0))
	case len(b) >= 20 && b[0] == 0:
		return binary.BigEndian.Uint32(b[12:]), known(uint64(binary.BigEndian.Uint32(b[16:])), 1<<32-1)
	}
	return 0, 0
}

// known is n, or 0 when it is the number that says that it is not known.
func known(n, unknown uint64) int64 {
	if n == unknown || n > 1<<62 {
		return 0
	}
	return int64(n)
}

func (m *mp4) track(trak []byte, movie uint32) (*mp4Track, error) {
	t := &mp4Track{}
	tkhd := find(trak, "tkhd")
	id, matrix := 12, 40
	if len(tkhd) > 0 && tkhd[0] == 1 {
		id, matrix = 20, 52
	}
	if len(tkhd) < matrix+36 {
		return nil, fmt.Errorf("%w: a track without a head", ErrFormat)
	}
	t.ID = int(binary.BigEndian.Uint32(tkhd[id:]))
	t.Rotation = turned(tkhd[matrix:])
	mdia := find(trak, "mdia")
	var length int64
	t.scale, length = mediaTime(find(mdia, "mdhd"))
	t.Duration = ticks(length, t.scale)
	if b := find(mdia, "hdlr"); len(b) >= 12 {
		switch string(b[8:12]) {
		case "vide":
			t.Kind = Video
		case "soun":
			t.Kind = Audio
		}
	}
	t.edits(find(trak, "edts", "elst"), movie)
	stbl := find(mdia, "minf", "stbl")
	t.describe(find(stbl, "stsd"))
	return t, t.list(stbl, m.size)
}

// turned is how far the matrix of a track turns its picture.
func turned(b []byte) int {
	at := func(i int) int32 { return int32(binary.BigEndian.Uint32(b[4*i:])) }
	switch a, b, c, d := at(0), at(1), at(3), at(4); {
	case a == 0 && d == 0 && b > 0 && c < 0:
		return 90
	case a < 0 && d < 0 && b == 0 && c == 0:
		return 180
	case a == 0 && d == 0 && b < 0 && c > 0:
		return 270
	}
	return 0
}

// edits reads where the track begins. Only edits that leave something out
// at the start, or wait there, are followed.
func (t *mp4Track) edits(b []byte, movie uint32) {
	if len(b) < 8 {
		return
	}
	wide, n := b[0] == 1, int(min(binary.BigEndian.Uint32(b[4:]), 1<<16))
	b = b[8:]
	for range n {
		var length, from int64
		switch {
		case wide && len(b) >= 20:
			length, from = int64(binary.BigEndian.Uint64(b)), int64(binary.BigEndian.Uint64(b[8:]))
			b = b[20:]
		case !wide && len(b) >= 12:
			length, from = int64(binary.BigEndian.Uint32(b)), int64(int32(binary.BigEndian.Uint32(b[4:])))
			b = b[12:]
		default:
			return
		}
		if from >= 0 {
			t.shift += from
			return
		}
		// Nothing is shown for a while.
		if movie > 0 && length < 1<<40 {
			t.shift -= length * int64(t.scale) / int64(movie)
		}
	}
}

// describe reads the first of the sample descriptions.
func (t *mp4Track) describe(b []byte) {
	if len(b) < 8 {
		return
	}
	for x := range boxes(b[8:]) {
		t.Codec = x.kind
		switch t.Kind {
		case Video:
			if len(x.body) < 78 {
				return
			}
			t.Width = int(binary.BigEndian.Uint16(x.body[24:]))
			t.Height = int(binary.BigEndian.Uint16(x.body[26:]))
			more := x.body[78:]
			switch x.kind {
			case "avc1", "avc3":
				t.Codec = "h264"
				t.sets, t.prefix = avcSets(find(more, "avcC"))
			case "hvc1", "hev1":
				t.Codec = "hevc"
				t.Config = find(more, "hvcC")
			case "vp08":
				t.Codec = "vp8"
			case "vp09":
				t.Codec = "vp9"
			case "av01":
				t.Codec = "av1"
				t.Config = find(more, "av1C")
			}
		case Audio:
			if len(x.body) < 28 {
				return
			}
			t.Channels = int(binary.BigEndian.Uint16(x.body[16:]))
			t.SampleRate = int(binary.BigEndian.Uint16(x.body[24:]))
			more := x.body[28:]
			// QuickTime has more in the description, by its version.
			switch binary.BigEndian.Uint16(x.body[8:]) {
			case 1:
				more = more[min(16, len(more)):]
			case 2:
				more = more[min(36, len(more)):]
			}
			switch x.kind {
			case "mp4a":
				t.Codec = "aac"
				esds := find(more, "esds")
				if esds == nil {
					esds = find(more, "wave", "esds")
				}
				var object byte
				object, t.Config = streamConfig(esds)
				if object == 0x69 || object == 0x6b {
					t.Codec = "mp3"
				}
			case ".mp3":
				t.Codec = "mp3"
			case "Opus":
				t.Codec = "opus"
				t.Config = opusHead(find(more, "dOps"))
			case "fLaC":
				t.Codec = "flac"
			}
		}
		return
	}
}

// avcSets are the parameter sets of an avcC box in Annex B, and how many
// bytes the length before each NAL unit of the track has.
func avcSets(b []byte) (sets []byte, prefix int) {
	if len(b) < 7 {
		return nil, 4
	}
	prefix = int(b[4]&3) + 1
	rest := b[5:]
	for _, mask := range []byte{0x1f, 0xff} {
		if len(rest) < 1 {
			return sets, prefix
		}
		n := int(rest[0] & mask)
		rest = rest[1:]
		for range n {
			if len(rest) < 2 {
				return sets, prefix
			}
			size := int(binary.BigEndian.Uint16(rest))
			if len(rest) < 2+size {
				return sets, prefix
			}
			sets = append(append(sets, 0, 0, 0, 1), rest[2:2+size]...)
			rest = rest[2+size:]
		}
	}
	return sets, prefix
}

// streamConfig finds the kind of the stream and what its decoder needs in
// an esds box (ISO 14496-1).
func streamConfig(b []byte) (object byte, config []byte) {
	if len(b) < 4 {
		return 0, nil
	}
	b = b[4:]
	for len(b) >= 2 {
		tag, size, n := b[0], 0, 1
		for ; n < len(b) && n < 5; n++ {
			size = size<<7 | int(b[n]&0x7f)
			if b[n]&0x80 == 0 {
				n++
				break
			}
		}
		b = b[n:]
		size = min(size, len(b))
		switch tag {
		case 3: // the stream, with others in it
			if len(b) < 3 {
				return object, config
			}
			flags, skip := b[2], 3
			if flags&0x80 != 0 {
				skip += 2
			}
			if flags&0x40 != 0 && len(b) > skip {
				skip += 1 + int(b[skip])
			}
			if flags&0x20 != 0 {
				skip += 2
			}
			b = b[min(skip, len(b)):]
		case 4: // how it is decoded, with the next in it
			if len(b) < 13 {
				return object, config
			}
			object = b[0]
			b = b[13:]
		case 5:
			return object, b[:size]
		default:
			b = b[size:]
		}
	}
	return object, config
}

// opusHead makes the head an Ogg file has of a dOps box, which has the same
// in the other byte order.
func opusHead(b []byte) []byte {
	if len(b) < 11 {
		return nil
	}
	out := append([]byte("OpusHead\x01"), b[1])
	out = binary.LittleEndian.AppendUint16(out, binary.BigEndian.Uint16(b[2:]))
	out = binary.LittleEndian.AppendUint32(out, binary.BigEndian.Uint32(b[4:]))
	out = binary.LittleEndian.AppendUint16(out, binary.BigEndian.Uint16(b[8:]))
	return append(out, b[10:]...)
}

// table is the entries of a box that is a count and entries of size bytes,
// after skip more bytes.
func table(b []byte, skip, size int) []byte {
	if len(b) < 8+skip {
		return nil
	}
	n := uint64(binary.BigEndian.Uint32(b[4+skip:]))
	b = b[8+skip:]
	if most := uint64(len(b) / size); n > most {
		n = most
	}
	return b[:int(n)*size]
}

// list reads where the samples are, from the tables of a track.
func (t *mp4Track) list(stbl []byte, size int64) error {
	u32 := binary.BigEndian.Uint32
	stsz := find(stbl, "stsz")
	if len(stsz) < 12 {
		return nil // a fragmented file may have no tables
	}
	n, same := int(min(u32(stsz[8:]), maxPackets)), u32(stsz[4:])
	sizes := stsz[12:]
	if same == 0 {
		n = min(n, len(sizes)/4)
	} else {
		n = int(min(int64(n), size/int64(same)))
	}
	wide := false
	chunks := table(find(stbl, "stco"), 0, 4)
	if chunks == nil {
		wide, chunks = true, table(find(stbl, "co64"), 0, 8)
	}
	stride := 4
	if wide {
		stride = 8
	}
	runs := table(find(stbl, "stsc"), 0, 12)
	t.samples = make([]sample, 0, n)
	for c, run := 0, 0; c < len(chunks)/stride && len(t.samples) < n && len(runs) > 0; c++ {
		for run+1 < len(runs)/12 && int64(u32(runs[12*(run+1):])) <= int64(c)+1 {
			run++
		}
		at := int64(u32(chunks[c*stride:]))
		if wide {
			at = int64(binary.BigEndian.Uint64(chunks[c*stride:]))
		}
		for range u32(runs[12*run+4:]) {
			i := len(t.samples)
			if i >= n {
				break
			}
			s := sample{at: at, size: same}
			if same == 0 {
				s.size = u32(sizes[4*i:])
			}
			if at < 0 || at+int64(s.size) > size {
				// The file is cut off here.
				n = i
				break
			}
			at += int64(s.size)
			t.samples = append(t.samples, s)
		}
	}
	var i int
	var clock int64
	stts := table(find(stbl, "stts"), 0, 8)
	for ; len(stts) > 0; stts = stts[8:] {
		for range u32(stts) {
			if i >= len(t.samples) {
				break
			}
			t.samples[i].dts, t.samples[i].pts = clock, clock
			clock += int64(u32(stts[4:]))
			i++
		}
	}
	for ; i < len(t.samples); i++ {
		t.samples[i].dts, t.samples[i].pts = clock, clock
	}
	t.clock = clock
	i = 0
	for ctts := table(find(stbl, "ctts"), 0, 8); len(ctts) > 0; ctts = ctts[8:] {
		for range u32(ctts) {
			if i >= len(t.samples) {
				break
			}
			// The number has a sign in the second version, and in files
			// that say they are of the first.
			t.samples[i].pts += int64(int32(u32(ctts[4:])))
			i++
		}
	}
	if stss := find(stbl, "stss"); stss != nil {
		for keys := table(stss, 0, 4); len(keys) > 0; keys = keys[4:] {
			if k := int64(u32(keys)) - 1; k >= 0 && k < int64(len(t.samples)) {
				t.samples[k].key = true
			}
		}
	} else {
		for i := range t.samples {
			t.samples[i].key = true
		}
	}
	return nil
}

// more reads the next fragment. It is an error when there is none. m.mu is
// held, or nobody else has m yet.
func (m *mp4) more() error {
	if !m.fragmented {
		return io.EOF
	}
	for m.bad == nil {
		kind, body, end, err := m.top(m.next)
		if err != nil {
			m.bad = err
			break
		}
		start := m.next
		m.next = end
		if kind != "moof" {
			continue
		}
		if end-body > maxIndex {
			m.bad = ErrFormat
			break
		}
		b := make([]byte, end-body)
		if _, err := readAt(m.in, b, body); err != nil {
			m.bad = err
			break
		}
		for x := range boxes(b) {
			if x.kind == "traf" {
				m.fragment(x.body, start)
			}
		}
		return nil
	}
	return m.bad
}

// last is when the last fragment ends, from the index of the fragments that
// may be at the end of the file, or 0.
func (m *mp4) last() time.Duration {
	var b [16]byte
	if m.size < 16 {
		return 0
	}
	if _, err := readAt(m.in, b[:], m.size-16); err != nil || string(b[4:8]) != "mfro" {
		return 0
	}
	n := int64(binary.BigEndian.Uint32(b[12:]))
	if n < 24 || n > min(m.size, maxIndex) {
		return 0
	}
	index := make([]byte, n)
	if _, err := readAt(m.in, index, m.size-n); err != nil {
		return 0
	}
	var at uint64
	for x := range boxes(find(index, "mfra")) {
		if x.kind != "tfra" || len(x.body) < 16 {
			continue
		}
		// Entries of a time and a place, and three numbers of one to four
		// bytes.
		size := 8
		if x.body[0] == 1 {
			size = 16
		}
		more := 3
		for lengths := x.body[11]; lengths != 0; lengths >>= 2 {
			more += int(lengths & 3)
		}
		b := table(x.body, 8, size+more)
		if len(b) == 0 {
			continue
		}
		b = b[len(b)-size-more:]
		if size == 16 {
			at = max(at, binary.BigEndian.Uint64(b[8:]))
		} else {
			at = max(at, uint64(binary.BigEndian.Uint32(b[4:])))
		}
	}
	if at == 0 || at >= uint64(m.size) {
		return 0
	}
	// That fragment is read by a file that has nothing else.
	end := mp4{in: m.in, size: m.size, fragmented: true, next: int64(at)}
	for _, t := range m.all {
		end.all = append(end.all, &mp4Track{
			Track: t.Track, scale: t.scale, shift: t.shift,
			defaultTicks: t.defaultTicks, defaultSize: t.defaultSize, defaultFlags: t.defaultFlags,
		})
	}
	if end.more() != nil {
		return 0
	}
	var out time.Duration
	for _, t := range end.all {
		if len(t.samples) > 0 {
			out = max(out, ticks(t.clock-t.shift, t.scale))
		}
	}
	return out
}

// fragment adds the samples of a traf box, in the moof box at start.
func (m *mp4) fragment(traf []byte, start int64) {
	tfhd := find(traf, "tfhd")
	if len(tfhd) < 8 {
		return
	}
	t := m.byID(int(binary.BigEndian.Uint32(tfhd[4:])))
	if t == nil {
		return
	}
	flags := binary.BigEndian.Uint32(tfhd) & 0xffffff
	base, length, size, kind := start, t.defaultTicks, t.defaultSize, t.defaultFlags
	rest := tfhd[8:]
	word := func() uint32 {
		if len(rest) < 4 {
			return 0
		}
		v := binary.BigEndian.Uint32(rest)
		rest = rest[4:]
		return v
	}
	if flags&1 != 0 {
		base = int64(word())<<32 | int64(word())
	}
	if flags&2 != 0 {
		word()
	}
	if flags&8 != 0 {
		length = word()
	}
	if flags&0x10 != 0 {
		size = word()
	}
	if flags&0x20 != 0 {
		kind = word()
	}
	if b := find(traf, "tfdt"); len(b) >= 8 {
		if b[0] == 1 && len(b) >= 12 {
			t.clock = int64(binary.BigEndian.Uint64(b[4:]))
		} else {
			t.clock = int64(binary.BigEndian.Uint32(b[4:]))
		}
	}
	at := base
	for x := range boxes(traf) {
		if x.kind != "trun" || len(x.body) < 8 {
			continue
		}
		flags := binary.BigEndian.Uint32(x.body) & 0xffffff
		n := min(binary.BigEndian.Uint32(x.body[4:]), maxPackets)
		rest = x.body[8:]
		if flags&1 != 0 {
			at = base + int64(int32(word()))
		}
		first, special := uint32(0), flags&4 != 0
		if special {
			first = word()
		}
		each := 0
		for _, bit := range []uint32{0x100, 0x200, 0x400, 0x800} {
			if flags&bit != 0 {
				each += 4
			}
		}
		if each == 0 && size == 0 {
			continue // as many of nothing as it may claim
		}
		for i := range n {
			if len(rest) < each || len(t.samples) >= maxPackets || int64(len(t.samples)) > m.size {
				return
			}
			s, long, k := sample{at: at, size: size}, length, kind
			if special && i == 0 {
				k = first
			}
			if flags&0x100 != 0 {
				long = word()
			}
			if flags&0x200 != 0 {
				s.size = word()
			}
			if flags&0x400 != 0 {
				k = word()
			}
			s.dts, s.pts = t.clock, t.clock
			if flags&0x800 != 0 {
				s.pts += int64(int32(word()))
			}
			// A sample that is not a sync sample has this bit.
			s.key = k&0x10000 == 0
			if s.at < 0 || s.at+int64(s.size) > m.size {
				return
			}
			t.samples = append(t.samples, s)
			t.clock += int64(long)
			at += int64(s.size)
		}
	}
}

func (m *mp4) tracks() []Track {
	out := make([]Track, len(m.all))
	for i, t := range m.all {
		out[i] = t.Track
	}
	return out
}

func (m *mp4) duration() time.Duration { return m.whole }

func (m *mp4) reader(id int) Reader {
	if t := m.byID(id); t != nil {
		return &mp4Reader{m: m, t: t}
	}
	return nil
}

// mp4Reader reads the samples of a track.
type mp4Reader struct {
	m       *mp4
	t       *mp4Track
	at      int
	raw, nu []byte
}

// sample is sample i, which may be in a fragment that was not read yet.
func (r *mp4Reader) sample(i int) (sample, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	for i >= len(r.t.samples) {
		if err := r.m.more(); err != nil {
			return sample{}, err
		}
	}
	return r.t.samples[i], nil
}

func (r *mp4Reader) Next() (ggvd.Packet, error) {
	s, err := r.sample(r.at)
	if err != nil {
		return ggvd.Packet{}, err
	}
	if s.size > maxPacket {
		return ggvd.Packet{}, fmt.Errorf("demux: a packet of %d bytes", s.size)
	}
	r.raw = sized(r.raw, int(s.size))
	if _, err := readAt(r.m.in, r.raw, s.at); err != nil {
		return ggvd.Packet{}, err
	}
	r.at++
	p := ggvd.Packet{Data: r.raw, PTS: ticks(s.pts-r.t.shift, r.t.scale), Key: s.key}
	if r.t.Codec == "h264" {
		r.nu = r.nu[:0]
		if s.key {
			r.nu = append(r.nu, r.t.sets...)
		}
		r.nu = annexB(r.nu, r.raw, r.t.prefix)
		p.Data = r.nu
	}
	return p, nil
}

// sized is b with room for n bytes.
func sized(b []byte, n int) []byte {
	if cap(b) < n {
		return make([]byte, n, n+n/4)
	}
	return b[:n]
}

// annexB appends the NAL units in b, each after its length in prefix bytes,
// to out, each after a start code.
func annexB(out, b []byte, prefix int) []byte {
	for len(b) >= prefix {
		n := 0
		for _, v := range b[:prefix] {
			n = n<<8 | int(v)
		}
		b = b[prefix:]
		n = min(n, len(b))
		out = append(append(out, 0, 0, 0, 1), b[:n]...)
		b = b[n:]
	}
	return out
}

func (r *mp4Reader) Seek(to time.Duration) error {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	t := r.t
	// The fragments up to there are read first.
	for r.m.fragmented && (len(t.samples) == 0 || ticks(t.samples[len(t.samples)-1].dts-t.shift, t.scale) <= to) {
		if err := r.m.more(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
	}
	// The samples are in the order of dts, and pts is never before it by
	// much: a key frame's is what counts.
	i := sort.Search(len(t.samples), func(i int) bool { return ticks(t.samples[i].dts-t.shift, t.scale) > to })
	for i--; i > 0; i-- {
		if s := t.samples[i]; s.key && ticks(s.pts-t.shift, t.scale) <= to {
			break
		}
	}
	r.at = max(i, 0)
	return nil
}
