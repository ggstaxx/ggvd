//go:build linux

package vaapi

import "unsafe"

// The structures of va.h and va_enc_h264.h that an H.264 encoder fills,
// laid out as C lays them out. structs_linux_test.go holds their sizes
// and offsets to what a C compiler gives for the headers.

type configAttrib struct {
	typ   uint32
	value uint32
}

type surfaceAttrib struct {
	typ       uint32
	flags     uint32
	valueType uint32
	_         uint32
	value     uint64
}

type image struct {
	id        uint32
	format    [48]byte
	buf       uint32
	width     uint16
	height    uint16
	dataSize  uint32
	numPlanes uint32
	pitches   [3]uint32
	offsets   [3]uint32
	_         [28]byte
}

type pictureH264 struct {
	pictureID           uint32
	frameIdx            uint32
	flags               uint32
	topFieldOrderCnt    int32
	bottomFieldOrderCnt int32
	_                   [4]uint32
}

type seqParam struct {
	seqParameterSetID  uint8
	levelIDC           uint8
	intraPeriod        uint32
	intraIDRPeriod     uint32
	ipPeriod           uint32
	bitsPerSecond      uint32
	maxNumRefFrames    uint32
	pictureWidthInMBs  uint16
	pictureHeightInMBs uint16
	seqFields          uint32
	bitDepthLumaMinus8 uint8
	bitDepthChromaM8   uint8
	numRefFramesInPOC  uint8
	offsetForNonRefPic int32
	offsetTopToBottom  int32
	offsetForRefFrame  [256]int32
	frameCroppingFlag  uint8
	cropLeft           uint32
	cropRight          uint32
	cropTop            uint32
	cropBottom         uint32
	vuiPresent         uint8
	vuiFields          uint32
	aspectRatioIDC     uint8
	sarWidth           uint32
	sarHeight          uint32
	numUnitsInTick     uint32
	timeScale          uint32
	_                  [4]uint32
}

type picParam struct {
	currPic             pictureH264
	referenceFrames     [16]pictureH264
	codedBuf            uint32
	picParameterSetID   uint8
	seqParameterSetID   uint8
	lastPicture         uint8
	frameNum            uint16
	picInitQP           uint8
	numRefIdxL0Minus1   uint8
	numRefIdxL1Minus1   uint8
	chromaQPIndexOffset int8
	secondChromaQPOff   int8
	picFields           uint32
	_                   [4]uint32
}

type sliceParam struct {
	macroblockAddress      uint32
	numMacroblocks         uint32
	macroblockInfo         uint32
	sliceType              uint8
	picParameterSetID      uint8
	idrPicID               uint16
	picOrderCntLSB         uint16
	deltaPicOrderCntBottom int32
	deltaPicOrderCnt       [2]int32
	directSpatialMVPred    uint8
	numRefIdxOverride      uint8
	numRefIdxL0Minus1      uint8
	numRefIdxL1Minus1      uint8
	refPicList0            [32]pictureH264
	refPicList1            [32]pictureH264
	// The weights of weighted prediction, which is not used.
	_                  [778]byte
	cabacInitIDC       uint8
	sliceQPDelta       int8
	disableDeblocking  uint8
	sliceAlphaC0Offset int8
	sliceBetaOffset    int8
	_                  [4]uint32
}

// The parameters below go into a buffer after their type, a uint32.

type miscRateControlParam struct {
	typ              uint32
	bitsPerSecond    uint32
	targetPercentage uint32
	windowSize       uint32
	initialQP        uint32
	minQP            uint32
	basicUnitSize    uint32
	rcFlags          uint32
	icqQualityFactor uint32
	maxQP            uint32
	qualityFactor    uint32
	targetFrameSize  uint32
	_                [4]uint32
}

type miscFrameRateParam struct {
	typ            uint32
	frameRate      uint32
	frameRateFlags uint32
	_              [4]uint32
}

type miscHRDParam struct {
	typ                   uint32
	initialBufferFullness uint32
	bufferSize            uint32
	_                     [4]uint32
}

type packedHeaderParam struct {
	typ               uint32
	bitLength         uint32
	hasEmulationBytes uint8
	_                 [4]uint32
}

type codedSegment struct {
	size   uint32
	_      uint32
	status uint32
	_      uint32
	buf    unsafe.Pointer
	next   *codedSegment
	_      [4]uint32
}
