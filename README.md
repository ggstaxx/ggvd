# ggvd

Screen capture and real-time video encoding and decoding for
[ggui](https://github.com/ironpark/ggui) apps, without cgo. The video
counterpart of [ggau](https://github.com/ggstaxx/ggau).

ggvd is made for calls and screen sharing: a packet for each frame at
once, no B-frames, a bitrate that changes while the stream runs, and a key
frame on request. The network is the application's.

ggvd is new, and its API will change.

```go
enc, err := openh264.NewEncoder(ggvd.EncoderConfig{
	Width: 1920, Height: 1080, FrameRate: 30, Bitrate: 4_000_000,
}, openh264.EncoderOptions{})

for {
	frame, err := source.ReadFrame(ctx)
	packet, err := enc.Encode(frame)
	frame.Release()
	send(packet.Data, packet.PTS, packet.Key) // H.264, Annex B
}

enc.SetBitrate(1_500_000) // the network got worse
enc.ForceKeyFrame()       // the far end lost a packet
```

| Package | |
|---|---|
| `ggvd` | frames, and the Source, Encoder and Decoder interfaces |
| `openh264` | H.264 encoder and decoder on the processor, with libopenh264 |
| `ggvdtest` | test pictures, a source of them, PSNR |

System libraries are loaded at run time through
[purego](https://github.com/ebitengine/purego). None is needed to build,
and a package whose library is missing says so with an error that wraps
`ggvd.ErrUnavailable`.

The design, the survey of the ways to capture and encode on each system,
and the measurements are in [docs/design.md](docs/design.md).

## Tests

```sh
go test ./...
```

Tests of a backend skip when the machine lacks what it needs.
`GGVD_OPENH264_LIBRARY` names the OpenH264 library when it is not where
the system looks for libraries.

## License

[MIT](./LICENSE)
