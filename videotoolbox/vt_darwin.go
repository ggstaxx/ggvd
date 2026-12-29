//go:build darwin && !ios && (amd64 || arm64)

package videotoolbox

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/apple"
)

// callbackRecord is VTDecompressionOutputCallbackRecord.
type callbackRecord struct {
	fn     uintptr
	refcon uintptr
}

// The functions of VideoToolbox, Core Media and Core Foundation that
// the codecs call.
var (
	vtCompressionSessionCreate                func(allocator uintptr, width, height int32, codec uint32, spec, attrs, dataAllocator, callback, refcon uintptr, out *uintptr) int32
	vtCompressionSessionEncodeFrame           func(session, image uintptr, pts, duration apple.Time, properties, source uintptr, info *uint32) int32
	vtCompressionSessionCompleteFrames        func(session uintptr, until apple.Time) int32
	vtCompressionSessionPrepareToEncodeFrames func(session uintptr) int32
	vtCompressionSessionInvalidate            func(session uintptr)
	vtSessionSetProperty                      func(session, key, value uintptr) int32
	vtSessionCopyProperty                     func(session, key, allocator uintptr, out *uintptr) int32

	vtDecompressionSessionCreate                     func(allocator, format, spec, attrs uintptr, callback *callbackRecord, out *uintptr) int32
	vtDecompressionSessionDecodeFrame                func(session, sample uintptr, flags uint32, source uintptr, info *uint32) int32
	vtDecompressionSessionCanAcceptFormatDescription func(session, format uintptr) bool
	vtDecompressionSessionWaitForAsynchronousFrames  func(session uintptr) int32
	vtDecompressionSessionInvalidate                 func(session uintptr)

	cmVideoFormatDescriptionCreateFromH264ParameterSets func(allocator uintptr, count int, sets *unsafe.Pointer, sizes *int, lengthSize int32, out *uintptr) int32
	cmVideoFormatDescriptionGetH264ParameterSetAtIndex  func(format uintptr, index int, set *unsafe.Pointer, size, count *int, lengthSize *int32) int32
	cmBlockBufferCreateWithMemoryBlock                  func(allocator uintptr, block unsafe.Pointer, blockLength int, blockAllocator, source uintptr, offset, length int, flags uint32, out *uintptr) int32
	cmBlockBufferReplaceDataBytes                       func(source unsafe.Pointer, buffer uintptr, offset, length int) int32
	cmBlockBufferGetDataLength                          func(buffer uintptr) int
	cmBlockBufferCopyDataBytes                          func(buffer uintptr, offset, length int, to unsafe.Pointer) int32
	cmSampleBufferCreateReady                           func(allocator, data, format uintptr, samples, timings int, timing uintptr, sizes int, size *int, out *uintptr) int32

	cfDictionaryCreateMutable func(allocator uintptr, capacity int, keys, values uintptr) uintptr
	cfDictionarySetValue      func(dict, key, value uintptr)
	cfNumberCreate            func(allocator uintptr, kind int, value unsafe.Pointer) uintptr
	cfArrayCreateMutable      func(allocator uintptr, capacity int, callbacks uintptr) uintptr
	cfArrayAppendValue        func(array, value uintptr)
)

// Objects of the frameworks that are keys and values. One that an old
// macOS lacks is zero.
var (
	cfTrue, cfFalse                  uintptr
	dictionaryKeys, dictionaryValues uintptr
	arrayCallbacks                   uintptr

	keyRealTime, keyAllowReordering, keyProfileLevel, keyAverageBitRate   uintptr
	keyExpectedFrameRate, keyMaxKeyFrameInterval, keyDataRateLimits       uintptr
	keyUsingHardwareEncoder, keyEncoderID                                 uintptr
	keyColorPrimaries, keyTransferFunction, keyYCbCrMatrix                uintptr
	valueBT709Primaries, valueBT709Transfer, valueBT709Matrix             uintptr
	profileHigh, profileMain, profileBaseline, profileConstrained         uintptr
	specEnableHardwareEncoder, specRequireHardwareEncoder, specLowLatency uintptr
	frameForceKey                                                         uintptr

	specEnableHardwareDecoder, specRequireHardwareDecoder uintptr
	keyUsingHardwareDecoder                               uintptr

	bufferPixelFormat, bufferIOSurface, bufferWidth, bufferHeight uintptr
)

var (
	loadOnce sync.Once
	loadErr  error
)

func load() error {
	loadOnce.Do(func() { loadErr = loadAll() })
	return loadErr
}

func loadAll() error {
	if err := apple.Load(); err != nil {
		return err
	}
	vt, err := apple.Framework("VideoToolbox")
	if err != nil {
		return err
	}
	for _, f := range []struct {
		fn   any
		lib  uintptr
		name string
	}{
		{&vtCompressionSessionCreate, vt, "VTCompressionSessionCreate"},
		{&vtCompressionSessionEncodeFrame, vt, "VTCompressionSessionEncodeFrame"},
		{&vtCompressionSessionCompleteFrames, vt, "VTCompressionSessionCompleteFrames"},
		{&vtCompressionSessionPrepareToEncodeFrames, vt, "VTCompressionSessionPrepareToEncodeFrames"},
		{&vtCompressionSessionInvalidate, vt, "VTCompressionSessionInvalidate"},
		{&vtSessionSetProperty, vt, "VTSessionSetProperty"},
		{&vtSessionCopyProperty, vt, "VTSessionCopyProperty"},
		{&vtDecompressionSessionCreate, vt, "VTDecompressionSessionCreate"},
		{&vtDecompressionSessionDecodeFrame, vt, "VTDecompressionSessionDecodeFrame"},
		{&vtDecompressionSessionCanAcceptFormatDescription, vt, "VTDecompressionSessionCanAcceptFormatDescription"},
		{&vtDecompressionSessionWaitForAsynchronousFrames, vt, "VTDecompressionSessionWaitForAsynchronousFrames"},
		{&vtDecompressionSessionInvalidate, vt, "VTDecompressionSessionInvalidate"},
		{&cmVideoFormatDescriptionCreateFromH264ParameterSets, apple.CoreMedia, "CMVideoFormatDescriptionCreateFromH264ParameterSets"},
		{&cmVideoFormatDescriptionGetH264ParameterSetAtIndex, apple.CoreMedia, "CMVideoFormatDescriptionGetH264ParameterSetAtIndex"},
		{&cmBlockBufferCreateWithMemoryBlock, apple.CoreMedia, "CMBlockBufferCreateWithMemoryBlock"},
		{&cmBlockBufferReplaceDataBytes, apple.CoreMedia, "CMBlockBufferReplaceDataBytes"},
		{&cmBlockBufferGetDataLength, apple.CoreMedia, "CMBlockBufferGetDataLength"},
		{&cmBlockBufferCopyDataBytes, apple.CoreMedia, "CMBlockBufferCopyDataBytes"},
		{&cmSampleBufferCreateReady, apple.CoreMedia, "CMSampleBufferCreateReady"},
		{&cfDictionaryCreateMutable, apple.CoreFoundation, "CFDictionaryCreateMutable"},
		{&cfDictionarySetValue, apple.CoreFoundation, "CFDictionarySetValue"},
		{&cfNumberCreate, apple.CoreFoundation, "CFNumberCreate"},
		{&cfArrayCreateMutable, apple.CoreFoundation, "CFArrayCreateMutable"},
		{&cfArrayAppendValue, apple.CoreFoundation, "CFArrayAppendValue"},
	} {
		if err := apple.Register(f.fn, f.lib, f.name); err != nil {
			return err
		}
	}
	// The tables of functions that a dictionary of objects keeps its
	// keys and values with: their addresses, not what is at them.
	if dictionaryKeys, err = purego.Dlsym(apple.CoreFoundation, "kCFTypeDictionaryKeyCallBacks"); err != nil {
		return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	if dictionaryValues, err = purego.Dlsym(apple.CoreFoundation, "kCFTypeDictionaryValueCallBacks"); err != nil {
		return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	if arrayCallbacks, err = purego.Dlsym(apple.CoreFoundation, "kCFTypeArrayCallBacks"); err != nil {
		return fmt.Errorf("%w: %v", ggvd.ErrUnavailable, err)
	}
	for _, c := range []struct {
		at       *uintptr
		lib      uintptr
		name     string
		optional bool
	}{
		{&cfTrue, apple.CoreFoundation, "kCFBooleanTrue", false},
		{&cfFalse, apple.CoreFoundation, "kCFBooleanFalse", false},
		{&keyRealTime, vt, "kVTCompressionPropertyKey_RealTime", false},
		{&keyAllowReordering, vt, "kVTCompressionPropertyKey_AllowFrameReordering", false},
		{&keyProfileLevel, vt, "kVTCompressionPropertyKey_ProfileLevel", false},
		{&keyAverageBitRate, vt, "kVTCompressionPropertyKey_AverageBitRate", false},
		{&keyExpectedFrameRate, vt, "kVTCompressionPropertyKey_ExpectedFrameRate", false},
		{&keyMaxKeyFrameInterval, vt, "kVTCompressionPropertyKey_MaxKeyFrameInterval", false},
		{&keyDataRateLimits, vt, "kVTCompressionPropertyKey_DataRateLimits", true},
		{&keyUsingHardwareEncoder, vt, "kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder", true},
		{&keyEncoderID, vt, "kVTCompressionPropertyKey_EncoderID", true},
		{&keyColorPrimaries, vt, "kVTCompressionPropertyKey_ColorPrimaries", true},
		{&keyTransferFunction, vt, "kVTCompressionPropertyKey_TransferFunction", true},
		{&keyYCbCrMatrix, vt, "kVTCompressionPropertyKey_YCbCrMatrix", true},
		{&valueBT709Primaries, apple.CoreVideo, "kCVImageBufferColorPrimaries_ITU_R_709_2", true},
		{&valueBT709Transfer, apple.CoreVideo, "kCVImageBufferTransferFunction_ITU_R_709_2", true},
		{&valueBT709Matrix, apple.CoreVideo, "kCVImageBufferYCbCrMatrix_ITU_R_709_2", true},
		{&profileHigh, vt, "kVTProfileLevel_H264_High_AutoLevel", false},
		{&profileMain, vt, "kVTProfileLevel_H264_Main_AutoLevel", false},
		{&profileBaseline, vt, "kVTProfileLevel_H264_Baseline_AutoLevel", false},
		{&profileConstrained, vt, "kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel", true},
		{&specEnableHardwareEncoder, vt, "kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder", false},
		{&specRequireHardwareEncoder, vt, "kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder", false},
		{&specLowLatency, vt, "kVTVideoEncoderSpecification_EnableLowLatencyRateControl", true},
		{&frameForceKey, vt, "kVTEncodeFrameOptionKey_ForceKeyFrame", false},
		{&specEnableHardwareDecoder, vt, "kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder", false},
		{&specRequireHardwareDecoder, vt, "kVTVideoDecoderSpecification_RequireHardwareAcceleratedVideoDecoder", false},
		{&keyUsingHardwareDecoder, vt, "kVTDecompressionPropertyKey_UsingHardwareAcceleratedVideoDecoder", true},
		{&bufferPixelFormat, apple.CoreVideo, "kCVPixelBufferPixelFormatTypeKey", false},
		{&bufferIOSurface, apple.CoreVideo, "kCVPixelBufferIOSurfacePropertiesKey", false},
		{&bufferWidth, apple.CoreVideo, "kCVPixelBufferWidthKey", false},
		{&bufferHeight, apple.CoreVideo, "kCVPixelBufferHeightKey", false},
	} {
		v, err := apple.Constant(c.lib, c.name)
		if err != nil && !c.optional {
			return err
		}
		*c.at = v
	}
	return nil
}

// dictionary makes a dictionary of objects. The caller releases it.
func dictionary(pairs ...uintptr) uintptr {
	d := cfDictionaryCreateMutable(0, 0, dictionaryKeys, dictionaryValues)
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i] != 0 && pairs[i+1] != 0 {
			cfDictionarySetValue(d, pairs[i], pairs[i+1])
		}
	}
	return d
}

// number makes a CFNumber of an int32. The caller releases it.
func number(v int32) uintptr {
	// kCFNumberSInt32Type is 3.
	return cfNumberCreate(0, 3, unsafe.Pointer(&v))
}

func boolean(v bool) uintptr {
	if v {
		return cfTrue
	}
	return cfFalse
}

// setLimit holds a session to a number of bytes in any second, or does
// nothing where VideoToolbox has no such limit.
func setLimit(session uintptr, bytes int32) int32 {
	if keyDataRateLimits == 0 {
		return 0
	}
	a := cfArrayCreateMutable(0, 2, arrayCallbacks)
	defer apple.CFRelease(a)
	for _, v := range []int32{bytes, 1} {
		n := number(v)
		cfArrayAppendValue(a, n)
		apple.CFRelease(n)
	}
	return vtSessionSetProperty(session, keyDataRateLimits, a)
}

// setNumber sets a property of a session to a number.
func setNumber(session, key uintptr, v int32) int32 {
	if key == 0 {
		return 0
	}
	n := number(v)
	defer apple.CFRelease(n)
	return vtSessionSetProperty(session, key, n)
}

// property reads a property of a session that is a truth value.
func propertyBool(session, key uintptr) bool {
	if key == 0 {
		return false
	}
	var v uintptr
	if vtSessionCopyProperty(session, key, 0, &v) != 0 || v == 0 {
		return false
	}
	defer apple.CFRelease(v)
	return apple.CFBooleanGetValue(v)
}

// propertyString reads a property of a session that is text.
func propertyString(session, key uintptr) string {
	if key == 0 {
		return ""
	}
	var v uintptr
	if vtSessionCopyProperty(session, key, 0, &v) != 0 || v == 0 {
		return ""
	}
	defer apple.CFRelease(v)
	// A CFString is an NSString.
	return apple.GoString(objc.ID(v))
}

// sessions are the encoders and decoders, by the number that
// VideoToolbox hands back to their callbacks.
var (
	sessions    sync.Map
	sessionsMu  sync.Mutex
	lastSession uintptr
)

func register(v any) uintptr {
	sessionsMu.Lock()
	lastSession++
	id := lastSession
	sessionsMu.Unlock()
	sessions.Store(id, v)
	return id
}

// startCode is what a unit of H.264 follows in a byte stream.
var startCode = []byte{0, 0, 0, 1}
