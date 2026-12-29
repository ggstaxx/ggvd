//go:build linux

package vaapi

import (
	"testing"
	"unsafe"
)

// The sizes and offsets a C compiler gives for libva 2.24 (VA-API 1.24)
// on x86-64, which are those of arm64 as well.
func TestLayout(t *testing.T) {
	var (
		img   image
		pic   pictureH264
		seq   seqParam
		pp    picParam
		slice sliceParam
		rc    miscRateControlParam
		fr    miscFrameRateParam
		hrd   miscHRDParam
		ph    packedHeaderParam
		seg   codedSegment
		proc  pipelineParam
		prime primeDescriptor
		dpic  picParamH264
		dsl   sliceParamH264
	)
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"sizeof VAConfigAttrib", unsafe.Sizeof(configAttrib{}), 8},
		{"sizeof VASurfaceAttrib", unsafe.Sizeof(surfaceAttrib{}), 24},
		{"sizeof VAImage", unsafe.Sizeof(img), 120},
		{"VAImage.buf", unsafe.Offsetof(img.buf), 52},
		{"VAImage.data_size", unsafe.Offsetof(img.dataSize), 60},
		{"VAImage.pitches", unsafe.Offsetof(img.pitches), 68},
		{"VAImage.offsets", unsafe.Offsetof(img.offsets), 80},
		{"sizeof VAPictureH264", unsafe.Sizeof(pic), 36},
		{"sizeof VAPictureParameterBufferH264", unsafe.Sizeof(dpic), 672},
		{"dec pic.picture_width_in_mbs_minus1", unsafe.Offsetof(dpic.widthMbsMinus1), 612},
		{"dec pic.num_ref_frames", unsafe.Offsetof(dpic.numRefFrames), 618},
		{"dec pic.seq_fields", unsafe.Offsetof(dpic.seqFields), 620},
		{"dec pic.pic_init_qp_minus26", unsafe.Offsetof(dpic.picInitQPMinus26), 628},
		{"dec pic.pic_fields", unsafe.Offsetof(dpic.picFields), 632},
		{"dec pic.frame_num", unsafe.Offsetof(dpic.frameNum), 636},
		{"sizeof VAIQMatrixBufferH264", unsafe.Sizeof(iqMatrixH264{}), 240},
		{"sizeof VASliceParameterBufferH264", unsafe.Sizeof(dsl), 3128},
		{"dec slice.slice_data_bit_offset", unsafe.Offsetof(dsl.dataBitOffset), 12},
		{"dec slice.slice_type", unsafe.Offsetof(dsl.sliceType), 16},
		{"dec slice.slice_beta_offset_div2", unsafe.Offsetof(dsl.betaOffsetDiv2), 24},
		{"dec slice.RefPicList0", unsafe.Offsetof(dsl.list0), 28},
		{"dec slice.RefPicList1", unsafe.Offsetof(dsl.list1), 1180},
		{"dec slice.luma_log2_weight_denom", unsafe.Offsetof(dsl.lumaLog2Denom), 2332},
		{"dec slice.luma_weight_l0", unsafe.Offsetof(dsl.lumaWeightL0), 2336},
		{"dec slice.chroma_weight_l0", unsafe.Offsetof(dsl.chromaWeightL0), 2466},
		{"dec slice.chroma_offset_l0", unsafe.Offsetof(dsl.chromaOffsetL0), 2594},
		{"dec slice.luma_weight_l1_flag", unsafe.Offsetof(dsl.lumaWeightL1Flag), 2722},
		{"dec slice.chroma_offset_l1", unsafe.Offsetof(dsl.chromaOffsetL1), 2982},
		{"sizeof VAEncSequenceParameterBufferH264", unsafe.Sizeof(seq), 1132},
		{"seq.intra_period", unsafe.Offsetof(seq.intraPeriod), 4},
		{"seq.bits_per_second", unsafe.Offsetof(seq.bitsPerSecond), 16},
		{"seq.picture_width_in_mbs", unsafe.Offsetof(seq.pictureWidthInMBs), 24},
		{"seq.seq_fields", unsafe.Offsetof(seq.seqFields), 28},
		{"seq.offset_for_ref_frame", unsafe.Offsetof(seq.offsetForRefFrame), 44},
		{"seq.frame_cropping_flag", unsafe.Offsetof(seq.frameCroppingFlag), 1068},
		{"seq.frame_crop_right_offset", unsafe.Offsetof(seq.cropRight), 1076},
		{"seq.frame_crop_bottom_offset", unsafe.Offsetof(seq.cropBottom), 1084},
		{"seq.vui_parameters_present_flag", unsafe.Offsetof(seq.vuiPresent), 1088},
		{"seq.vui_fields", unsafe.Offsetof(seq.vuiFields), 1092},
		{"seq.num_units_in_tick", unsafe.Offsetof(seq.numUnitsInTick), 1108},
		{"seq.time_scale", unsafe.Offsetof(seq.timeScale), 1112},
		{"sizeof VAEncPictureParameterBufferH264", unsafe.Sizeof(pp), 648},
		{"pic.ReferenceFrames", unsafe.Offsetof(pp.referenceFrames), 36},
		{"pic.coded_buf", unsafe.Offsetof(pp.codedBuf), 612},
		{"pic.frame_num", unsafe.Offsetof(pp.frameNum), 620},
		{"pic.pic_init_qp", unsafe.Offsetof(pp.picInitQP), 622},
		{"pic.pic_fields", unsafe.Offsetof(pp.picFields), 628},
		{"sizeof VAEncSliceParameterBufferH264", unsafe.Sizeof(slice), 3140},
		{"slice.slice_type", unsafe.Offsetof(slice.sliceType), 12},
		{"slice.idr_pic_id", unsafe.Offsetof(slice.idrPicID), 14},
		{"slice.direct_spatial_mv_pred_flag", unsafe.Offsetof(slice.directSpatialMVPred), 32},
		{"slice.RefPicList0", unsafe.Offsetof(slice.refPicList0), 36},
		{"slice.RefPicList1", unsafe.Offsetof(slice.refPicList1), 1188},
		{"slice.cabac_init_idc", unsafe.Offsetof(slice.cabacInitIDC), 3118},
		{"slice.slice_beta_offset_div2", unsafe.Offsetof(slice.sliceBetaOffset), 3122},
		{"sizeof rate control", unsafe.Sizeof(rc), 4 + 60},
		{"rate control.rc_flags", unsafe.Offsetof(rc.rcFlags), 4 + 24},
		{"sizeof frame rate", unsafe.Sizeof(fr), 4 + 24},
		{"sizeof HRD", unsafe.Sizeof(hrd), 4 + 24},
		{"sizeof VAEncPackedHeaderParameterBuffer", unsafe.Sizeof(ph), 28},
		{"sizeof VACodedBufferSegment", unsafe.Sizeof(seg), 48},
		{"sizeof VARectangle", unsafe.Sizeof(rectangle{}), 8},
		{"sizeof VADRMPRIMESurfaceDescriptor", unsafe.Sizeof(prime), 312},
		{"prime.objects", unsafe.Offsetof(prime.objects), 16},
		{"prime.num_layers", unsafe.Offsetof(prime.numLayers), 80},
		{"prime.layers", unsafe.Offsetof(prime.layers), 84},
		{"sizeof prime.layers[0]", unsafe.Sizeof(prime.layers[0]), 56},
		{"sizeof VAProcColorProperties", unsafe.Sizeof(colorProperties{}), 8},
		{"sizeof VAProcPipelineParameterBuffer", unsafe.Sizeof(proc), 224},
		{"proc.surface_region", unsafe.Offsetof(proc.surfaceRegion), 8},
		{"proc.surface_color_standard", unsafe.Offsetof(proc.surfaceColorStandard), 16},
		{"proc.output_region", unsafe.Offsetof(proc.outputRegion), 24},
		{"proc.output_background_color", unsafe.Offsetof(proc.outputBackgroundColor), 32},
		{"proc.output_color_standard", unsafe.Offsetof(proc.outputColorStandard), 36},
		{"proc.filters", unsafe.Offsetof(proc.filters), 48},
		{"proc.num_filters", unsafe.Offsetof(proc.numFilters), 56},
		{"proc.input_color_properties", unsafe.Offsetof(proc.inputColor), 132},
		{"proc.output_color_properties", unsafe.Offsetof(proc.outputColor), 140},
		{"segment.status", unsafe.Offsetof(seg.status), 8},
		{"segment.buf", unsafe.Offsetof(seg.buf), 16},
		{"segment.next", unsafe.Offsetof(seg.next), 24},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d, and %d in C", c.name, c.got, c.want)
		}
	}
}
