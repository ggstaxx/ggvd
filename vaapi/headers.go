package vaapi

// The parameter sets of an H.264 stream, written here and handed to the
// driver to put before a key frame, so that the stream says what this
// package wants said: that no picture is out of order, and how its
// colours are to be read.

// bits writes a bit string, most significant bit first.
type bits struct {
	b    []byte
	free uint // the bits of the last byte not yet written
}

// u writes the low n bits of v.
func (w *bits) u(n uint, v uint32) {
	for n > 0 {
		if w.free == 0 {
			w.b = append(w.b, 0)
			w.free = 8
		}
		take := min(n, w.free)
		w.b[len(w.b)-1] |= byte(v>>(n-take)&(1<<take-1)) << (w.free - take)
		w.free -= take
		n -= take
	}
}

func (w *bits) flag(v bool) {
	if v {
		w.u(1, 1)
	} else {
		w.u(1, 0)
	}
}

// ue writes v as an Exp-Golomb code.
func (w *bits) ue(v uint32) {
	v++
	n := uint(0)
	for v>>n > 1 {
		n++
	}
	w.u(n, 0)
	w.u(n+1, v)
}

// se writes v as a signed Exp-Golomb code.
func (w *bits) se(v int32) {
	if v > 0 {
		w.ue(uint32(2*v - 1))
	} else {
		w.ue(uint32(-2 * v))
	}
}

// trailing ends the payload: a one, and zeros to the end of the byte.
func (w *bits) trailing() {
	w.u(1, 1)
	w.free = 0
}

// nal wraps a payload as a NAL unit after a start code, with the bytes
// that keep a start code from appearing inside it.
func nal(header byte, payload []byte) []byte {
	out := []byte{0, 0, 0, 1, header}
	zeros := 0
	for _, b := range payload {
		if zeros >= 2 && b <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// Profile is the set of coding tools an encoder may use.
type Profile uint8

const (
	// ConstrainedBaseline is what every decoder reads, and what calls
	// agree on when they agree on nothing else. It is the zero value.
	ConstrainedBaseline Profile = iota
	// Main adds the better of the two entropy codings.
	Main
	// High adds the 8x8 transform as well, and spends the fewest bits.
	High
)

func (p Profile) idc() uint32 {
	switch p {
	case Main:
		return 77
	case High:
		return 100
	}
	return 66
}

// cabac reports whether the profile codes with CABAC.
func (p Profile) cabac() bool { return p != ConstrainedBaseline }

// stream is what the parameter sets say.
type stream struct {
	profile       Profile
	level         uint32
	width, height int
	frameRate     int
	// log2MaxFrameNum is the number of bits of a frame number.
	log2MaxFrameNum uint32
}

func (s stream) mbWidth() int  { return (s.width + 15) / 16 }
func (s stream) mbHeight() int { return (s.height + 15) / 16 }

// levelFor is the lowest level that allows the size and the frame rate,
// from table A-1 of the standard.
func levelFor(width, height, frameRate int) uint32 {
	mbs := ((width + 15) / 16) * ((height + 15) / 16)
	rate := mbs * frameRate
	for _, l := range []struct {
		level     uint32
		rate, mbs int
	}{
		{30, 40500, 1620},
		{31, 108000, 3600},
		{32, 216000, 5120},
		{40, 245760, 8192},
		{42, 522240, 8704},
		{50, 589824, 22080},
		{51, 983040, 36864},
		{52, 2073600, 36864},
		{60, 4177920, 139264},
		{61, 8355840, 139264},
		{62, 16711680, 139264},
	} {
		if rate <= l.rate && mbs <= l.mbs {
			return l.level
		}
	}
	return 62
}

// sps is the sequence parameter set, as a NAL unit.
func (s stream) sps() []byte {
	var w bits
	w.u(8, s.profile.idc())
	// Constrained Baseline is Baseline that Main decodes too.
	w.flag(s.profile == ConstrainedBaseline)
	w.flag(s.profile == ConstrainedBaseline || s.profile == Main)
	w.u(6, 0)
	w.u(8, s.level)
	w.ue(0) // seq_parameter_set_id
	if s.profile == High {
		w.ue(1) // chroma_format_idc: 4:2:0
		w.ue(0) // bit_depth_luma_minus8
		w.ue(0) // bit_depth_chroma_minus8
		w.u(1, 0)
		w.u(1, 0) // seq_scaling_matrix_present_flag
	}
	w.ue(s.log2MaxFrameNum - 4)
	// Picture order count type 2: pictures are shown in the order they
	// are coded.
	w.ue(2)
	w.ue(1) // max_num_ref_frames
	w.u(1, 0)
	w.ue(uint32(s.mbWidth() - 1))
	w.ue(uint32(s.mbHeight() - 1))
	w.u(1, 1) // frame_mbs_only_flag
	w.u(1, 1) // direct_8x8_inference_flag
	cropRight, cropBottom := (16*s.mbWidth()-s.width)/2, (16*s.mbHeight()-s.height)/2
	w.flag(cropRight != 0 || cropBottom != 0)
	if cropRight != 0 || cropBottom != 0 {
		w.ue(0)
		w.ue(uint32(cropRight))
		w.ue(0)
		w.ue(uint32(cropBottom))
	}

	w.u(1, 1) // vui_parameters_present_flag
	w.u(1, 0) // aspect_ratio_info_present_flag
	w.u(1, 0) // overscan_info_present_flag
	w.u(1, 1) // video_signal_type_present_flag
	w.u(3, 5) // video_format: unspecified
	w.u(1, 0) // video_full_range_flag
	w.u(1, 1) // colour_description_present_flag
	w.u(8, 1) // colour_primaries: BT.709
	w.u(8, 1) // transfer_characteristics: BT.709
	w.u(8, 1) // matrix_coefficients: BT.709
	w.u(1, 0) // chroma_loc_info_present_flag
	w.u(1, 1) // timing_info_present_flag
	w.u(32, 1)
	w.u(32, uint32(2*s.frameRate))
	w.u(1, 0) // fixed_frame_rate_flag
	w.u(1, 0) // nal_hrd_parameters_present_flag
	w.u(1, 0) // vcl_hrd_parameters_present_flag
	w.u(1, 0) // pic_struct_present_flag
	w.u(1, 1) // bitstream_restriction_flag
	w.u(1, 1) // motion_vectors_over_pic_boundaries_flag
	w.ue(0)   // max_bytes_per_pic_denom
	w.ue(0)   // max_bits_per_mb_denom
	w.ue(15)  // log2_max_mv_length_horizontal
	w.ue(15)  // log2_max_mv_length_vertical
	// No picture is held back for one that comes later: a decoder shows
	// each as soon as it has decoded it.
	w.ue(0) // max_num_reorder_frames
	w.ue(1) // max_dec_frame_buffering
	w.trailing()
	return nal(0x67, w.b)
}

// pps is the picture parameter set, as a NAL unit.
func (s stream) pps() []byte {
	var w bits
	w.ue(0) // pic_parameter_set_id
	w.ue(0) // seq_parameter_set_id
	w.flag(s.profile.cabac())
	w.u(1, 0) // bottom_field_pic_order_in_frame_present_flag
	w.ue(0)   // num_slice_groups_minus1
	w.ue(0)   // num_ref_idx_l0_default_active_minus1
	w.ue(0)   // num_ref_idx_l1_default_active_minus1
	w.u(1, 0) // weighted_pred_flag
	w.u(2, 0) // weighted_bipred_idc
	w.se(0)   // pic_init_qp_minus26
	w.se(0)   // pic_init_qs_minus26
	w.se(0)   // chroma_qp_index_offset
	w.u(1, 1) // deblocking_filter_control_present_flag
	w.u(1, 0) // constrained_intra_pred_flag
	w.u(1, 0) // redundant_pic_cnt_present_flag
	if s.profile == High {
		w.u(1, 1) // transform_8x8_mode_flag
		w.u(1, 0) // pic_scaling_matrix_present_flag
		w.se(0)   // second_chroma_qp_index_offset
	}
	w.trailing()
	return nal(0x68, w.b)
}
