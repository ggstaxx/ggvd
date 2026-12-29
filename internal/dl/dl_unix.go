//go:build (linux || darwin) && !android && !ios && (amd64 || arm64)

package dl

import "github.com/ebitengine/purego"

// Supported says that libraries can be loaded on this system.
const Supported = true

func open(name string) (uintptr, error) {
	return purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
}

func sym(handle uintptr, name string) (uintptr, error) { return purego.Dlsym(handle, name) }

func closeLib(handle uintptr) { purego.Dlclose(handle) }

// Call calls the C function at fn with integer and pointer arguments,
// and returns what it returns. A pointer given as a uintptr in the call
// itself stays valid for the call.
//
//go:uintptrescapes
func Call(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := purego.SyscallN(fn, args...)
	return r
}

// Callback makes a C function that calls fn, a Go function of integer
// and pointer arguments with at most one such result. It is never freed,
// and a program has room for some two thousand of them: make each once.
func Callback(fn any) uintptr { return purego.NewCallback(fn) }
