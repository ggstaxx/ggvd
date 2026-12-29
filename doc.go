// Package ggvd captures screens and encodes and decodes video in real
// time, without cgo. It is made for calls and screen sharing in ggui apps:
// a frame is coded as soon as it is given, with no pictures held back, and
// the bitrate and the next key frame are the caller's to change while the
// stream runs.
//
// The package holds what the parts share: a [Frame] of pixels in CPU or GPU
// memory, a [Source] of frames, such as a screen, and an [Encoder] and a
// [Decoder] of [Packet] values. The parts themselves are in packages of
// their own, one for each system interface or library, and an application
// imports the ones it wants. The package videoview shows frames in a ggui
// window.
//
// The network is the application's. A Packet is one coded picture with
// its time, in the form RTP payloaders take, and nothing here sends it.
package ggvd
