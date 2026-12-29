//go:build linux

package portal

import (
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd/internal/dl"
)

// What a node offers is asked of the node itself, before the stream is
// connected to it, because the offer of the stream decides what both
// get, and a wrong one costs more than a copy:
//
//   - a stream that takes GPU memory and mapped memory gets mapped
//     memory from the portal of Hyprland, whatever it prefers;
//   - a stream that takes GPU memory alone fails with a node that has
//     none, and the failure ends the stream of the node too: GStreamer's
//     stops for good.
//
// So the stream asks for GPU memory alone when the node offers it, and
// for mapped memory alone when it does not.

// method is function number n of an interface of the library, and the
// object to call it with. An object of the library begins with struct
// spa_interface: its type, its version, and the functions with their
// data. The functions are a version and then pointers.
func method(object uintptr, n int) (fn, data uintptr) {
	p := *(*unsafe.Pointer)(unsafe.Pointer(&object))
	funcs := *(*unsafe.Pointer)(unsafe.Add(p, 16))
	return *(*uintptr)(unsafe.Add(funcs, 8*n)), *(*uintptr)(unsafe.Add(p, 24))
}

// unhook takes a listener out of the list it is in, as spa_hook_remove
// does: struct spa_hook begins with the links to the next and the one
// before.
func unhook(hook *[48]byte) {
	next := *(*unsafe.Pointer)(unsafe.Pointer(&hook[0]))
	prev := *(*unsafe.Pointer)(unsafe.Pointer(&hook[8]))
	if next == nil || prev == nil {
		return
	}
	*(*unsafe.Pointer)(prev) = next
	*(*unsafe.Pointer)(unsafe.Add(next, 8)) = prev
}

// peerOffersDMABuf asks the node for the formats it offers, and reports
// whether one is DMA-BUFs that this package takes. It is false when the
// node does not answer within a second. It runs on the goroutine of the
// stream, with the loop entered: iterate and data are the loop's.
func (s *stream) peerOffersDMABuf(node uint32, iterate, data uintptr) bool {
	p := s.p
	if node == anyNode {
		return false
	}
	// pw_core_methods: add_listener, hello, sync, pong, error,
	// get_registry. pw_registry_methods: add_listener, bind.
	// pw_node_methods: add_listener, subscribe_params, enum_params.
	fn, object := method(s.core, 6)
	registry := dl.Call(fn, object, 3, 0)
	if registry == 0 {
		return false
	}
	defer dl.Call(p.proxyDestroy, registry)
	fn, object = method(registry, 2)
	proxy := dl.Call(fn, object, uintptr(node), uintptr(unsafe.Pointer(cString("PipeWire:Interface:Node"))), 3, 0)
	if proxy == 0 {
		return false
	}
	defer dl.Call(p.proxyDestroy, proxy)

	s.peerLinear, s.peerDone = false, false
	nodeHook, coreHook := new([48]byte), new([48]byte)
	fn, object = method(proxy, 1)
	dl.Call(fn, object, uintptr(unsafe.Pointer(nodeHook)), uintptr(unsafe.Pointer(p.nodeEvents)), s.id)
	fn, object = method(s.core, 1)
	dl.Call(fn, object, uintptr(unsafe.Pointer(coreHook)), uintptr(unsafe.Pointer(p.coreEvents)), s.id)
	defer unhook(coreHook)

	// Every format, and then a word from the server that comes after
	// them.
	fn, object = method(proxy, 3)
	dl.Call(fn, object, 0, paramEnumFormat, 0, 0xffffffff, 0)
	fn, object = method(s.core, 3)
	s.peerSeq = int32(dl.Call(fn, object, 0, 0)) & 0x3fffffff
	for until := time.Now().Add(time.Second); !s.peerDone && time.Now().Before(until) && !s.closed.Load(); {
		dl.Call(iterate, data, 20)
	}
	return s.peerDone && s.peerLinear
}

// peerParam is told one format of the node.
func (s *stream) peerParam(id uint32, param uintptr) {
	if id != paramEnumFormat || param == 0 {
		return
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&param))
	size := 8 + int(*(*uint32)(p))
	if size > 1<<16 {
		return
	}
	if offersLinear(unsafe.Slice((*byte)(p), size)) {
		s.peerLinear = true
	}
}
