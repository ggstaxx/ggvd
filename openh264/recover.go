package openh264

// A burst of frames that cost far more than the bitrate gives, such as a
// screen that fades in over a wallpaper, leaves the library with poor
// pictures for long after, in two ways. Its rate control pays the debt
// back by giving every frame a fraction of its share, for seconds. And
// in its mode for screens a block that does not change in the source is
// skipped, however badly it was coded while the burst lasted: what stood
// still stays poor until a key frame, at the full bitrate. A screen share
// begins with such a burst.
//
// A key frame ends both: the library starts its accounts anew and codes
// every block again. recovery sees the burst in the sizes of the frames
// and asks for a key frame when it is over. That forgives the debt, so
// the stream is above its bitrate over those seconds; it is done once in
// a while at most.
type recovery struct {
	// debt is the bytes that frames other than key frames spent above
	// the bitrate, and never below zero.
	debt float64
	// burst says that the debt was large, and calm counts the frames in
	// a row since then that were not costly.
	burst bool
	calm  int
	// wait is the frames until a key frame may be asked for again.
	wait int
}

const (
	// The debt that makes a burst, and the time between two key frames
	// that are asked for, in seconds of the bitrate.
	recoveryDebt = 0.5
	recoveryWait = 10
	// A frame is costly above this many times its share of the bitrate.
	recoveryCostly = 2
)

// note takes the size in bytes of a frame that was coded, at a bitrate
// in bits a second and a rate in frames a second, and reports whether
// the next frame is to be a key frame.
func (r *recovery) note(size int, key bool, bitrate, frameRate int) bool {
	share := float64(bitrate) / 8 / float64(frameRate)
	if r.wait > 0 {
		r.wait--
	}
	// A key frame is costly by its nature, and is not a burst.
	if key {
		return false
	}
	r.debt = max(0, r.debt+float64(size)-share)
	if r.debt >= recoveryDebt*share*float64(frameRate) {
		r.burst = true
	}
	if !r.burst {
		return false
	}
	if float64(size) > recoveryCostly*share {
		r.calm = 0
		return false
	}
	// A third of a second without a costly frame: the burst is over.
	if r.calm++; r.calm < max(frameRate/3, 3) || r.wait > 0 {
		return false
	}
	*r = recovery{wait: recoveryWait * frameRate}
	return true
}
