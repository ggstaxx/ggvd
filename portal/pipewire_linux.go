//go:build linux

package portal

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ggstaxx/ggvd"
	"github.com/ggstaxx/ggvd/internal/dl"
)

// pw is libpipewire, once loaded.
type pw struct {
	init                                   uintptr
	loopNew, loopDestroy                   uintptr
	contextNew, contextDestroy             uintptr
	contextConnect, contextConnectFD       uintptr
	coreDisconnect                         uintptr
	propertiesNewString                    uintptr
	streamNew, streamDestroy               uintptr
	streamAddListener, streamConnect       uintptr
	streamUpdateParams                     uintptr
	streamDequeueBuffer, streamQueueBuffer uintptr
	onState, onParam, onProcess            uintptr
	// events is struct pw_stream_events, which every stream shares.
	events *[96]byte
}

var (
	pwOnce   sync.Once
	pwLoaded *pw
	pwErr    error

	// streams are the streams that run, by the number given to the
	// library as the data of their callbacks.
	streamsMu  sync.Mutex
	streams    = map[uintptr]*stream{}
	lastStream uintptr
)

func loadPipeWire() (*pw, error) {
	pwOnce.Do(func() {
		lib, err := dl.Open("libpipewire-0.3.so.0")
		if err != nil {
			pwErr = fmt.Errorf("portal: %w", err)
			return
		}
		p := &pw{}
		err = lib.Syms(
			"pw_init", &p.init,
			"pw_loop_new", &p.loopNew,
			"pw_loop_destroy", &p.loopDestroy,
			"pw_context_new", &p.contextNew,
			"pw_context_destroy", &p.contextDestroy,
			"pw_context_connect", &p.contextConnect,
			"pw_context_connect_fd", &p.contextConnectFD,
			"pw_core_disconnect", &p.coreDisconnect,
			"pw_properties_new_string", &p.propertiesNewString,
			"pw_stream_new", &p.streamNew,
			"pw_stream_destroy", &p.streamDestroy,
			"pw_stream_add_listener", &p.streamAddListener,
			"pw_stream_connect", &p.streamConnect,
			"pw_stream_update_params", &p.streamUpdateParams,
			"pw_stream_dequeue_buffer", &p.streamDequeueBuffer,
			"pw_stream_queue_buffer", &p.streamQueueBuffer,
		)
		if err != nil {
			pwErr = fmt.Errorf("portal: %w: %w", ggvd.ErrUnavailable, err)
			return
		}
		dl.Call(p.init, 0, 0)
		// The library calls these on the thread that iterates the loop
		// of a stream, which is the stream's own goroutine.
		p.onState = dl.Callback(func(data uintptr, old, state int32, message uintptr) uintptr {
			if s := lookup(data); s != nil {
				s.stateChanged(state, message)
			}
			return 0
		})
		p.onParam = dl.Callback(func(data uintptr, id uint32, param uintptr) uintptr {
			if s := lookup(data); s != nil {
				s.paramChanged(id, param)
			}
			return 0
		})
		p.onProcess = dl.Callback(func(data uintptr) uintptr {
			if s := lookup(data); s != nil {
				s.process()
			}
			return 0
		})
		// version, destroy, state_changed, control_info, io_changed,
		// param_changed, add_buffer, remove_buffer, process.
		p.events = new([96]byte)
		*(*uint32)(unsafe.Pointer(&p.events[0])) = 2
		*(*uintptr)(unsafe.Pointer(&p.events[16])) = p.onState
		*(*uintptr)(unsafe.Pointer(&p.events[40])) = p.onParam
		*(*uintptr)(unsafe.Pointer(&p.events[64])) = p.onProcess
		pwLoaded = p
	})
	return pwLoaded, pwErr
}

func lookup(id uintptr) *stream {
	streamsMu.Lock()
	defer streamsMu.Unlock()
	return streams[id]
}

const (
	stateError     = -1
	stateStreaming = 3

	// PW_STREAM_FLAG_AUTOCONNECT and PW_STREAM_FLAG_MAP_BUFFERS.
	streamFlags = 1<<0 | 1<<2
	anyNode     = 0xffffffff
)

// stream takes the video of one PipeWire node. A goroutine locked to its
// thread makes it, iterates its loop and takes it down: the library's
// objects of one loop are used from one thread.
type stream struct {
	p  *pw
	id uintptr

	// The library's objects, which are the goroutine's.
	loop, context, core, stream uintptr
	hook                        *[48]byte
	format                      videoFormat
	hasFormat                   bool
	pool                        ggvd.Pool
	first                       int64
	hasFirst                    bool
	began                       time.Time

	// frames holds the last frame that nobody read yet.
	frames chan *ggvd.Frame
	// failed is closed when the stream ends by itself, after err is
	// set.
	failed chan struct{}
	err    error
	closed atomic.Bool
	done   chan struct{}
}

// openStream starts taking the video of a node. fd is a connection to
// PipeWire that the stream takes over, as the portal gives one, or -1 for
// the PipeWire of the session.
func openStream(fd int, node uint32) (*stream, error) {
	p, err := loadPipeWire()
	if err != nil {
		return nil, err
	}
	s := &stream{p: p, frames: make(chan *ggvd.Frame, 1), failed: make(chan struct{}), done: make(chan struct{}), began: time.Now()}
	streamsMu.Lock()
	lastStream++
	s.id = lastStream
	streams[s.id] = s
	streamsMu.Unlock()
	started := make(chan error, 1)
	go s.run(fd, node, started)
	if err := <-started; err != nil {
		<-s.done
		return nil, err
	}
	return s, nil
}

func cString(s string) *byte {
	b := append([]byte(s), 0)
	return &b[0]
}

func (s *stream) run(fd int, node uint32, started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.done)
	defer func() {
		streamsMu.Lock()
		delete(streams, s.id)
		streamsMu.Unlock()
	}()
	p := s.p
	defer s.destroy()

	if s.loop = dl.Call(p.loopNew, 0); s.loop == 0 {
		started <- errors.New("portal: pw_loop_new failed")
		return
	}
	if s.context = dl.Call(p.contextNew, s.loop, 0, 0); s.context == 0 {
		started <- errors.New("portal: pw_context_new failed")
		return
	}
	if fd >= 0 {
		s.core = dl.Call(p.contextConnectFD, s.context, uintptr(fd), 0, 0)
	} else {
		s.core = dl.Call(p.contextConnect, s.context, 0, 0)
	}
	if s.core == 0 {
		started <- fmt.Errorf("portal: %w: no connection to PipeWire", ggvd.ErrUnavailable)
		return
	}
	props := dl.Call(p.propertiesNewString, uintptr(unsafe.Pointer(cString("media.type=Video media.category=Capture media.role=Screen"))))
	// The stream takes the properties over.
	if s.stream = dl.Call(p.streamNew, s.core, uintptr(unsafe.Pointer(cString("ggvd"))), props); s.stream == 0 {
		started <- errors.New("portal: pw_stream_new failed")
		return
	}
	s.hook = new([48]byte)
	dl.Call(p.streamAddListener, s.stream, uintptr(unsafe.Pointer(s.hook)), uintptr(unsafe.Pointer(p.events)), s.id)

	format := enumFormat()
	params := [1]unsafe.Pointer{unsafe.Pointer(&format[0])}
	if r := int32(dl.Call(p.streamConnect, s.stream, 0, uintptr(node), streamFlags, uintptr(unsafe.Pointer(&params[0])), 1)); r < 0 {
		started <- fmt.Errorf("portal: pw_stream_connect failed with %d", r)
		return
	}
	runtime.KeepAlive(format)
	started <- nil

	// struct pw_loop has its control interface third, and that has the
	// functions and their data after its type and version.
	control := *(*unsafe.Pointer)(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&s.loop)), 16))
	funcs := *(*unsafe.Pointer)(unsafe.Add(control, 16))
	data := *(*uintptr)(unsafe.Add(control, 24))
	enter := *(*uintptr)(unsafe.Add(funcs, 24))
	leave := *(*uintptr)(unsafe.Add(funcs, 32))
	iterate := *(*uintptr)(unsafe.Add(funcs, 40))
	dl.Call(enter, data)
	for !s.closed.Load() && s.err == nil {
		// Close is seen within this long.
		dl.Call(iterate, data, 50)
	}
	dl.Call(leave, data)
	if s.err != nil {
		close(s.failed)
	}
}

func (s *stream) destroy() {
	p := s.p
	if s.stream != 0 {
		dl.Call(p.streamDestroy, s.stream)
	}
	if s.core != 0 {
		dl.Call(p.coreDisconnect, s.core)
	}
	if s.context != 0 {
		dl.Call(p.contextDestroy, s.context)
	}
	if s.loop != 0 {
		dl.Call(p.loopDestroy, s.loop)
	}
	// A frame nobody read goes back.
	select {
	case f := <-s.frames:
		f.Release()
	default:
	}
}

func (s *stream) stateChanged(state int32, message uintptr) {
	if state != stateError || s.err != nil {
		return
	}
	text := "the stream failed"
	if message != 0 {
		var b []byte
		for p := *(*unsafe.Pointer)(unsafe.Pointer(&message)); *(*byte)(p) != 0 && len(b) < 512; p = unsafe.Add(p, 1) {
			b = append(b, *(*byte)(p))
		}
		text = string(b)
	}
	s.err = errors.New("portal: PipeWire: " + text)
}

func (s *stream) paramChanged(id uint32, param uintptr) {
	if id != paramFormat || param == 0 {
		return
	}
	p := *(*unsafe.Pointer)(unsafe.Pointer(&param))
	size := 8 + int(*(*uint32)(p))
	f, ok := parseFormat(unsafe.Slice((*byte)(p), size))
	if !ok {
		s.err = errors.New("portal: PipeWire settled on a format that was not asked for")
		return
	}
	s.format, s.hasFormat = f, true
	buffers, meta := buffersParam(), metaParam()
	params := [2]unsafe.Pointer{unsafe.Pointer(&buffers[0]), unsafe.Pointer(&meta[0])}
	dl.Call(s.p.streamUpdateParams, s.stream, uintptr(unsafe.Pointer(&params[0])), 2)
	runtime.KeepAlive(buffers)
	runtime.KeepAlive(meta)
}

// process takes the newest buffer of the stream, copies it to a frame,
// and gives every buffer back.
func (s *stream) process() {
	var newest uintptr
	for {
		b := dl.Call(s.p.streamDequeueBuffer, s.stream)
		if b == 0 {
			break
		}
		if newest != 0 {
			dl.Call(s.p.streamQueueBuffer, s.stream, newest)
		}
		newest = b
	}
	if newest == 0 {
		return
	}
	defer dl.Call(s.p.streamQueueBuffer, s.stream, newest)
	if !s.hasFormat {
		return
	}
	// struct pw_buffer starts with its struct spa_buffer: the numbers
	// of metas and datas, and then the two arrays.
	buf := *(*unsafe.Pointer)(*(*unsafe.Pointer)(unsafe.Pointer(&newest)))
	nMetas, nDatas := *(*uint32)(buf), *(*uint32)(unsafe.Add(buf, 4))
	if nDatas == 0 {
		return
	}
	// struct spa_data: the memory at 24 and the chunk at 32. struct
	// spa_chunk: offset, size, stride, flags.
	d := *(*unsafe.Pointer)(unsafe.Add(buf, 16))
	mem := *(*unsafe.Pointer)(unsafe.Add(d, 24))
	maxSize := int(*(*uint32)(unsafe.Add(d, 20)))
	chunk := *(*unsafe.Pointer)(unsafe.Add(d, 32))
	if mem == nil || chunk == nil {
		return
	}
	offset, size := int(*(*uint32)(chunk)), int(*(*uint32)(unsafe.Add(chunk, 4)))
	stride, flags := int(*(*int32)(unsafe.Add(chunk, 8))), *(*int32)(unsafe.Add(chunk, 12))
	w, h := s.format.width, s.format.height
	if stride == 0 {
		stride = 4 * w
	}
	// A chunk without data, or one marked as corrupted, is no frame.
	if flags&1 != 0 || size == 0 || stride < 4*w || offset+stride*(h-1)+4*w > maxSize {
		return
	}
	pts, corrupted := s.header(buf, nMetas)
	if corrupted {
		return
	}
	src := unsafe.Slice((*byte)(unsafe.Add(mem, offset)), stride*(h-1)+4*w)
	f := s.pool.Get(s.format.format, w, h)
	dst := f.Planes[0]
	for y := range h {
		copy(dst.Data[y*dst.Stride:][:4*w], src[y*stride:])
	}
	f.PTS = pts
	// The frame nobody read makes way.
	for {
		select {
		case s.frames <- f:
			return
		default:
		}
		select {
		case old := <-s.frames:
			old.Release()
		default:
		}
	}
}

// header reads the time of a buffer from its header, as the time since
// the first frame, and whether the header says the buffer is corrupted.
// Without a header the time is the clock's.
func (s *stream) header(buf unsafe.Pointer, nMetas uint32) (pts time.Duration, corrupted bool) {
	metas := *(*unsafe.Pointer)(unsafe.Add(buf, 8))
	for i := range nMetas {
		// struct spa_meta: type, size, data.
		m := unsafe.Add(metas, 16*uintptr(i))
		data := *(*unsafe.Pointer)(unsafe.Add(m, 8))
		if *(*uint32)(m) != metaHeader || *(*uint32)(unsafe.Add(m, 4)) < metaHeaderSize || data == nil {
			continue
		}
		// struct spa_meta_header: flags, offset, pts, dts_offset, seq.
		if *(*uint32)(data)&2 != 0 {
			return 0, true
		}
		if ns := *(*int64)(unsafe.Add(data, 8)); ns > 0 {
			if !s.hasFirst {
				s.first, s.hasFirst = ns, true
			}
			return time.Duration(ns - s.first), false
		}
	}
	return time.Since(s.began), false
}

// close ends the stream and waits for its goroutine.
func (s *stream) close() {
	s.closed.Store(true)
	<-s.done
}
