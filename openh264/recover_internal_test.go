package openh264

import "testing"

func TestRecoveryAsksForAKeyFrame(t *testing.T) {
	// 6 Mbit/s at 30 frames a second: 25000 bytes a frame.
	const bitrate, rate = 6_000_000, 30
	feed := func(r *recovery, n, size int) (asked int) {
		for range n {
			if r.note(size, false, bitrate, rate) {
				asked++
			}
		}
		return asked
	}

	// Frames near their share, small or not, and a first key frame of
	// any size, are no burst.
	var steady recovery
	steady.note(2_000_000, true, bitrate, rate)
	n := feed(&steady, 300, 2000) + feed(&steady, 300, 20000)
	for range 150 {
		n += feed(&steady, 1, 10000) + feed(&steady, 1, 40000)
	}
	if n != 0 {
		t.Errorf("a steady stream was asked for %d key frames", n)
	}

	// A burst: a key frame once it has been over for a third of a
	// second, whatever the size of the frames that follow it.
	for _, after := range []int{4000, 20000, 45000} {
		var r recovery
		if n := feed(&r, 4, 200_000); n != 0 {
			t.Errorf("asked for a key frame while the burst lasts")
		}
		if n := feed(&r, 9, after); n != 0 {
			t.Errorf("frames of %d bytes: asked for a key frame after 9 frames", after)
		}
		if n := feed(&r, 1, after); n != 1 {
			t.Errorf("frames of %d bytes: not asked for a key frame after 10 frames", after)
		}
		// The key frame comes, and no other is asked for within ten
		// seconds, though there is another burst.
		r.note(300_000, true, bitrate, rate)
		if n := feed(&r, 4, 200_000) + feed(&r, 280, after); n != 0 {
			t.Errorf("frames of %d bytes: asked for %d more key frames within ten seconds", after, n)
		}
		if n := feed(&r, 30, after); n != 1 {
			t.Errorf("frames of %d bytes: asked for %d key frames once ten seconds had passed", after, n)
		}
	}

	// A burst that has not ended asks for nothing.
	var busy recovery
	if n := feed(&busy, 300, 60000); n != 0 {
		t.Errorf("asked for %d key frames while every frame was costly", n)
	}
}
