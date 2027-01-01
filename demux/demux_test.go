package demux_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/auto"
	"github.com/ggstaxx/ggvd/demux"
)

func open(t testing.TB, name string) *demux.File {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := demux.Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}

// The files are two seconds of a picture of 160x120 at 15 pictures a
// second, with a key frame at least every ten, and a tone. FFmpeg made
// them.
var files = []struct {
	name, video, audio string
	rate, channels     int
	rotation           int
}{
	{name: "bframes.mp4", video: "h264", audio: "aac", rate: 48000, channels: 1},
	{name: "fragments.mp4", video: "h264", audio: "aac", rate: 48000, channels: 1},
	{name: "plain.mov", video: "h264", audio: "twos", rate: 8000, channels: 1, rotation: 270},
	{name: "vp8.webm", video: "vp8", audio: "vorbis", rate: 48000, channels: 1},
	{name: "vp9.webm", video: "vp9", audio: "opus", rate: 48000, channels: 1},
	{name: "deep.webm", video: "vp9"},
	{name: "matroska.mkv", video: "h264", audio: "opus", rate: 48000, channels: 1},
}

func TestTracks(t *testing.T) {
	for _, want := range files {
		f := open(t, want.name)
		if d := f.Duration(); d < 1900*time.Millisecond || d > 2200*time.Millisecond {
			t.Errorf("%s: %v long", want.name, d)
		}
		v, ok := f.First(demux.Video)
		if !ok || v.Codec != want.video || v.Width != 160 || v.Height != 120 || v.Rotation != want.rotation {
			t.Errorf("%s: the video is %+v", want.name, v)
		}
		a, ok := f.First(demux.Audio)
		if ok != (want.audio != "") || a.Codec != want.audio || a.SampleRate != want.rate || a.Channels != want.channels {
			t.Errorf("%s: the sound is %+v", want.name, a)
		}
		switch want.audio {
		case "aac", "opus", "vorbis":
			if len(a.Config) == 0 {
				t.Errorf("%s: nothing to set the decoder of the sound up with", want.name)
			}
		}
	}
}

// packets reads a track to its end.
func packets(t testing.TB, r demux.Reader) []ggvd.Packet {
	t.Helper()
	var out []ggvd.Packet
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		p.Data = bytes.Clone(p.Data)
		out = append(out, p)
	}
}

func TestPackets(t *testing.T) {
	for _, want := range files {
		f := open(t, want.name)
		v, _ := f.First(demux.Video)
		all := packets(t, f.Reader(v.ID))
		if len(all) != 30 || !all[0].Key {
			t.Errorf("%s: %d pictures, the first a key frame: %v", want.name, len(all), all[0].Key)
		}
		keys, times := 0, []time.Duration{}
		for _, p := range all {
			if p.Key {
				keys++
			}
			times = append(times, p.PTS)
		}
		if keys < 3 || keys > 6 {
			t.Errorf("%s: %d key frames", want.name, keys)
		}
		slices.Sort(times)
		for i, at := range times {
			if d := at - time.Duration(i)*time.Second/15; d.Abs() > 30*time.Millisecond {
				t.Errorf("%s: picture %d is at %v", want.name, i, at)
				break
			}
		}
		if want.audio == "" {
			continue
		}
		a, _ := f.First(demux.Audio)
		sound := packets(t, f.Reader(a.ID))
		if last := sound[len(sound)-1].PTS; len(sound) < 2 || last < 1500*time.Millisecond || last > 2100*time.Millisecond {
			t.Errorf("%s: %d packets of sound, the last at %v", want.name, len(sound), last)
		}
	}
}

func TestSeek(t *testing.T) {
	for _, want := range files {
		f := open(t, want.name)
		v, _ := f.First(demux.Video)
		r := f.Reader(v.ID)
		all := packets(t, r)
		for _, to := range []time.Duration{time.Second, 0, 1900 * time.Millisecond, 300 * time.Millisecond, time.Minute, -time.Second} {
			best := 0
			for i, p := range all {
				if p.Key && p.PTS <= to {
					best = i
				}
			}
			if err := r.Seek(to); err != nil {
				t.Fatalf("%s: to %v: %v", want.name, to, err)
			}
			rest := packets(t, r)
			if len(rest) != len(all)-best || !bytes.Equal(rest[0].Data, all[best].Data) || rest[0].PTS != all[best].PTS {
				t.Errorf("%s: after a seek to %v there are %d packets from %v on, want %d from %v", want.name, to, len(rest), rest[0].PTS, len(all)-best, all[best].PTS)
			}
		}
		if a, ok := f.First(demux.Audio); ok {
			s := f.Reader(a.ID)
			if err := s.Seek(time.Second); err != nil {
				t.Fatal(err)
			}
			if p, err := s.Next(); err != nil || p.PTS > time.Second || p.PTS < 700*time.Millisecond {
				t.Errorf("%s: the sound of a second in begins at %v, %v", want.name, p.PTS, err)
			}
		}
	}
}

// TestDecode has every picture of every file decoded, where the libraries
// are.
func TestDecode(t *testing.T) {
	for _, want := range files {
		t.Run(want.name, func(t *testing.T) {
			f := open(t, want.name)
			v, _ := f.First(demux.Video)
			codec, ok := v.VideoCodec()
			if !ok {
				t.Fatal("no codec")
			}
			d, err := auto.NewDecoder(codec, auto.DecoderOptions{Reorder: v.Reorder})
			if errors.Is(err, ggvd.ErrUnavailable) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			n, last := 0, -time.Second
			take := func(p *ggvd.Frame, err error) bool {
				if err != nil {
					t.Fatal(err)
				}
				if p == nil {
					return false
				}
				if p.Width != 160 || p.Height != 120 || p.PTS <= last {
					t.Errorf("picture %d of %dx%d at %v, after %v", n, p.Width, p.Height, p.PTS, last)
				}
				if n == 5 {
					look(t, p)
				}
				last = p.PTS
				n++
				p.Release()
				return true
			}
			for _, p := range packets(t, f.Reader(v.ID)) {
				take(d.Decode(p))
			}
			if late, ok := d.(ggvd.Flusher); ok {
				for take(late.Flush()) {
				}
			}
			if n != 30 {
				t.Errorf("%d pictures of 30", n)
			}
		})
	}
}

// look checks the colors of some places of the picture, so that planes that
// are mixed up show. GGVD_TEST_PICTURES is a folder to write the picture to.
func look(t *testing.T, p *ggvd.Frame) {
	t.Helper()
	to := ggvd.NewFrame(ggvd.FormatRGBX, p.Width, p.Height)
	if err := ggvd.Convert(to, p); err != nil {
		t.Fatal(err)
	}
	for x, want := range map[int][3]bool{10: {true, false, false}, 40: {false, true, false}, 95: {false, false, true}} {
		c := to.Planes[0].Data[100*to.Planes[0].Stride+4*x:]
		for i := range 3 {
			if want[i] != (c[i] > 128) {
				t.Errorf("the bar at %d has the color %v", x, c[:3])
				break
			}
		}
	}
	if dir := os.Getenv("GGVD_TEST_PICTURES"); dir != "" {
		b := []byte("P6 160 120 255\n")
		for i := 0; i < len(to.Planes[0].Data); i += 4 {
			b = append(b, to.Planes[0].Data[i:i+3]...)
		}
		os.WriteFile(dir+"/"+t.Name()[len("TestDecode/"):]+".ppm", b, 0o644)
	}
}

func TestDamaged(t *testing.T) {
	for _, want := range files {
		data, err := os.ReadFile("testdata/" + want.name)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < len(data); n += 997 {
			read(data[:n])
		}
		for i := 0; i < min(len(data), 6000); i += 3 {
			bad := bytes.Clone(data)
			bad[i] ^= byte(1 + i%255)
			read(bad)
		}
	}
}

// read goes through all of a file, whatever is in it: it is to end, and
// not to panic.
func read(data []byte) {
	f, err := demux.Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return
	}
	for _, t := range f.Tracks() {
		r := f.Reader(t.ID)
		for range 10000 {
			if _, err := r.Next(); err != nil {
				break
			}
		}
		_ = r.Seek(time.Second)
		_, _ = r.Next()
	}
}

func FuzzOpen(f *testing.F) {
	for _, want := range files {
		data, err := os.ReadFile("testdata/" + want.name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) { read(data) })
}

func TestNotAVideo(t *testing.T) {
	for _, data := range []string{"", "GIF89a", "RIFF0000WEBPVP8 and more", "OggS and more of it"} {
		if _, err := demux.Open(bytes.NewReader([]byte(data)), int64(len(data))); !errors.Is(err, demux.ErrFormat) {
			t.Errorf("%q: %v", data, err)
		}
	}
}
