//go:build windows && (amd64 || arm64)

package dl

import (
	"syscall"

	"github.com/ebitengine/purego"
)

// Supported says that libraries can be loaded on this system.
const Supported = true

func open(name string) (uintptr, error) {
	h, err := syscall.LoadLibrary(name)
	return uintptr(h), err
}

func sym(handle uintptr, name string) (uintptr, error) {
	return syscall.GetProcAddress(syscall.Handle(handle), name)
}

func closeLib(handle uintptr) { syscall.FreeLibrary(syscall.Handle(handle)) }

// Call calls the C function at fn with integer and pointer arguments,
// and returns what it returns. A pointer given as a uintptr in the call
// itself stays valid for the call.
//
//go:uintptrescapes
func Call(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := purego.SyscallN(fn, args...)
	return r
}
