package ggvd

import "fmt"

// PixelFormat is how the pixels of a [Frame] are laid out in memory.
type PixelFormat uint8

const (
	// FormatUnknown is no format: the zero value.
	FormatUnknown PixelFormat = iota
	// FormatBGRA is one plane of four bytes a pixel: blue, green, red and
	// alpha, in that order in memory. Wayland and DRM call it ARGB8888.
	FormatBGRA
	// FormatBGRX is FormatBGRA with a fourth byte that means nothing.
	// Wayland and DRM call it XRGB8888. Screens are captured in it.
	FormatBGRX
	// FormatRGBA is one plane of four bytes a pixel: red, green, blue and
	// alpha, as in an image.NRGBA.
	FormatRGBA
	// FormatRGBX is FormatRGBA with a fourth byte that means nothing.
	FormatRGBX
	// FormatI420 is three planes: luma, then the two chroma planes at half
	// the width and half the height. Software codecs work in it.
	FormatI420
	// FormatNV12 is two planes: luma, then one plane of both chroma
	// samples interleaved, at half the width and half the height. Hardware
	// codecs work in it.
	FormatNV12
)

func (f PixelFormat) String() string {
	switch f {
	case FormatUnknown:
		return "unknown"
	case FormatBGRA:
		return "BGRA"
	case FormatBGRX:
		return "BGRX"
	case FormatRGBA:
		return "RGBA"
	case FormatRGBX:
		return "RGBX"
	case FormatI420:
		return "I420"
	case FormatNV12:
		return "NV12"
	}
	return fmt.Sprintf("PixelFormat(%d)", uint8(f))
}

// Planes is the number of planes a frame of the format has.
func (f PixelFormat) Planes() int {
	switch f {
	case FormatBGRA, FormatBGRX, FormatRGBA, FormatRGBX:
		return 1
	case FormatNV12:
		return 2
	case FormatI420:
		return 3
	}
	return 0
}

// IsRGB reports whether the format holds red, green and blue rather than
// luma and chroma.
func (f PixelFormat) IsRGB() bool {
	return f == FormatBGRA || f == FormatBGRX || f == FormatRGBA || f == FormatRGBX
}

// planeSize is the least stride and the number of rows of a plane of a
// frame that is w by h pixels.
func (f PixelFormat) planeSize(plane, w, h int) (stride, rows int) {
	switch {
	case f.IsRGB():
		return 4 * w, h
	case plane == 0:
		return w, h
	case f == FormatNV12:
		return 2 * ((w + 1) / 2), (h + 1) / 2
	}
	return (w + 1) / 2, (h + 1) / 2
}

// DRM format codes, as drm_fourcc.h names them, for the formats above.
const (
	fourccARGB8888 = 0x34325241 // AR24
	fourccXRGB8888 = 0x34325258 // XR24
	fourccABGR8888 = 0x34324241 // AB24
	fourccXBGR8888 = 0x34324258 // XB24
	fourccNV12     = 0x3231564e // NV12
	fourccYUV420   = 0x32315559 // YU12
)

// FourCC is the DRM format code of the format, or zero if it has none.
func (f PixelFormat) FourCC() uint32 {
	switch f {
	case FormatBGRA:
		return fourccARGB8888
	case FormatBGRX:
		return fourccXRGB8888
	case FormatRGBA:
		return fourccABGR8888
	case FormatRGBX:
		return fourccXBGR8888
	case FormatNV12:
		return fourccNV12
	case FormatI420:
		return fourccYUV420
	}
	return 0
}

// FormatFromFourCC is the format a DRM format code names, or
// FormatUnknown.
func FormatFromFourCC(code uint32) PixelFormat {
	for f := FormatBGRA; f <= FormatNV12; f++ {
		if f.FourCC() == code {
			return f
		}
	}
	return FormatUnknown
}

// Matrix says which standard turns the luma and chroma of a frame into
// red, green and blue.
type Matrix uint8

const (
	// MatrixBT709 is that of high definition video, and the zero value:
	// what an RGB frame is converted with unless another is asked for.
	MatrixBT709 Matrix = iota
	// MatrixBT601 is that of standard definition video.
	MatrixBT601
)

// Color is how the samples of a luma and chroma frame are to be read. It
// means nothing for an RGB frame.
type Color struct {
	Matrix Matrix
	// FullRange says that luma runs from 0 to 255, and not from 16 to
	// 235 as video does.
	FullRange bool
}
