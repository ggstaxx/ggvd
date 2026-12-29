// Package dl loads shared libraries at run time and calls into them,
// without cgo.
package dl

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ggstaxx/ggvd"
)

// Lib is a loaded library.
type Lib struct {
	handle uintptr
	// Path is the name the library was found under.
	Path string
}

// Open loads the first of the libraries named that is found. A name
// without a directory is looked for where the system looks for
// libraries. The error wraps ggvd.ErrUnavailable.
func Open(names ...string) (*Lib, error) {
	if !Supported {
		return nil, fmt.Errorf("%w: libraries are not loaded on this system without cgo", ggvd.ErrUnavailable)
	}
	var errs []string
	for _, name := range names {
		if name == "" {
			continue
		}
		handle, err := open(name)
		if err == nil {
			return &Lib{handle: handle, Path: name}, nil
		}
		errs = append(errs, err.Error())
	}
	return nil, fmt.Errorf("%w: %s", ggvd.ErrUnavailable, strings.Join(errs, "; "))
}

// Sym is the address of a symbol of the library.
func (l *Lib) Sym(name string) (uintptr, error) {
	addr, err := sym(l.handle, name)
	if err != nil {
		return 0, fmt.Errorf("%w: %s lacks %s", ggvd.ErrUnavailable, l.Path, name)
	}
	return addr, nil
}

// Syms finds a symbol for each name, and stores it where the pointer
// after the name says.
func (l *Lib) Syms(pairs ...any) error {
	var errs []error
	for i := 0; i+1 < len(pairs); i += 2 {
		addr, err := l.Sym(pairs[i].(string))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		*pairs[i+1].(*uintptr) = addr
	}
	return errors.Join(errs...)
}

// Close unloads the library.
func (l *Lib) Close() { closeLib(l.handle) }
