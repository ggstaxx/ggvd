package main

import (
	"fmt"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/openh264"
)

func newEncoder(name string, cfg ggvd.EncoderConfig, threads int) (ggvd.Encoder, error) {
	switch name {
	case "openh264":
		return openh264.NewEncoder(cfg, openh264.EncoderOptions{Threads: threads})
	case "openh264-high":
		return openh264.NewEncoder(cfg, openh264.EncoderOptions{Threads: threads, Profile: openh264.High})
	}
	return nil, fmt.Errorf("no encoder called %q", name)
}
