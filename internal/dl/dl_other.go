//go:build !((linux || darwin || windows) && !android && !ios && (amd64 || arm64))

package dl

import "errors"

// Supported says that libraries can be loaded on this system.
const Supported = false

func open(string) (uintptr, error) { return 0, errors.ErrUnsupported }

func sym(uintptr, string) (uintptr, error) { return 0, errors.ErrUnsupported }

func closeLib(uintptr) {}

// Call panics: no library is ever loaded on this system.
func Call(uintptr, ...uintptr) uintptr { panic("dl: Call without a library") }
