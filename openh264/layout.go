package openh264

// Where the fields of the structures of codec_app_def.h and codec_def.h
// are, on a system with 64-bit pointers. They are the same from version
// 1.8 to 2.7 but for the size of SLayerBSInfo: later versions add fields
// to the ends of structures. The buffers below are larger than any of
// them.
const (
	// SEncParamExt.
	encParamSize     = 2048
	epUsageType      = 0
	epPicWidth       = 4
	epPicHeight      = 8
	epTargetBitrate  = 12
	epRCMode         = 16
	epMaxFrameRate   = 20
	epTemporalLayers = 24
	epSpatialLayers  = 28
	epLayer0         = 32
	epIntraPeriod    = 836
	epSpsPpsID       = 844
	epPrefixNal      = 848
	epEntropyCoding  = 856
	epFrameSkip      = 860
	epMaxBitrate     = 864
	epLongTermRef    = 880
	epThreads        = 892
	epDenoise        = 908

	// Its SSpatialLayerConfig.
	slWidth         = 0
	slHeight        = 4
	slFrameRate     = 8
	slBitrate       = 12
	slMaxBitrate    = 16
	slProfile       = 20
	slSliceMode     = 32
	slSliceNum      = 36
	slSignalPresent = 184
	slVideoFormat   = 185
	slFullRange     = 186
	slColorDescr    = 187
	slPrimaries     = 188
	slTransfer      = 189
	slMatrix        = 190

	// SSourcePicture.
	sourcePictureSize = 128
	spColorFormat     = 0
	spStride          = 4
	spData            = 24
	spWidth           = 56
	spHeight          = 60
	spTimeStamp       = 64

	// SFrameBSInfo: a count, the layers, and the type of the frame
	// after them.
	frameInfoSize = 16384
	fiLayerNum    = 0
	fiLayers      = 8
	maxLayers     = 128
	// The size of an SLayerBSInfo, before version 2.6 and from it on.
	layerSize18  = 40
	layerSize26  = 56
	liNalCount   = 16
	liNalLengths = 24
	liBuf        = 32

	// SDecodingParam.
	decParamSize    = 128
	dpErrorConceal  = 16
	dpBitstreamType = 28

	// SBufferInfo.
	bufferInfoSize = 256
	biStatus       = 0
	biTimeIn       = 8
	biTimeOut      = 16
	biWidth        = 24
	biHeight       = 28
	biFormat       = 32
	biStride       = 36
)

// Values of the enumerations.
const (
	usageCamera = 0
	usageScreen = 1

	rcBitrate = 1

	profileBaseline = 66
	profileHigh     = 100

	sliceSingle = 0
	sliceFixed  = 1

	formatI420 = 23

	frameIDR  = 1
	frameSkip = 4

	videoFormatUndefined = 5
	colorBT709           = 1

	encOptionBitrate     = 5
	encOptionTraceLevel  = 25
	decOptionEndOfStream = 1
	decOptionTraceLevel  = 9

	errorConcealDisable = 0
)

// Indices into the table of functions of an encoder, and of a decoder.
const (
	encInitializeExt    = 1
	encGetDefaultParams = 2
	encUninitialize     = 3
	encEncodeFrame      = 4
	encForceIntraFrame  = 6
	encSetOption        = 7

	decInitialize         = 0
	decUninitialize       = 1
	decDecodeFrameNoDelay = 3
	// FlushFrame came with version 2.1, before SetOption.
	decFlushFrame  = 5
	decSetOption20 = 7
	decSetOption21 = 8
)
