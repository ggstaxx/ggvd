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

	"golang.org/x/sys/unix"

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
	onState, onParam, onProcess, onRemove  uintptr
	proxyDestroy                           uintptr
	onNodeParam, onCoreDone                uintptr
	// struct pw_node_events and struct pw_core_events, for asking a
	// node what it offers.
	nodeEvents, coreEvents *[96]byte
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
			"pw_proxy_destroy", &p.proxyDestroy,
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
		p.onRemove = dl.Callback(func(data uintptr, buffer uintptr) uintptr {
			if s := lookup(data); s != nil {
				s.removed(buffer)
			}
			return 0
		})
		*(*uintptr)(unsafe.Pointer(&p.events[56])) = p.onRemove
		*(*uintptr)(unsafe.Pointer(&p.events[64])) = p.onProcess
		// A node event: version, info, param. A core event: version,
		// info, done.
		p.onNodeParam = dl.Callback(func(data uintptr, seq int32, id, index, next uint32, param uintptr) uintptr {
			if s := lookup(data); s != nil {
				s.peerParam(id, param)
			}
			return 0
		})
		p.onCoreDone = dl.Callback(func(data uintptr, id uint32, seq int32) uintptr {
			if s := lookup(data); s != nil && id == 0 && seq&0x3fffffff == s.peerSeq {
				s.peerDone = true
			}
			return 0
		})
		p.nodeEvents, p.coreEvents = new([96]byte), new([96]byte)
		*(*uintptr)(unsafe.Pointer(&p.nodeEvents[16])) = p.onNodeParam
		*(*uintptr)(unsafe.Pointer(&p.coreEvents[16])) = p.onCoreDone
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
	// The time of the first frame in its header and by the clock, the
	// time given to the last frame, and whether the clock is what
	// times are taken from.
	first           int64
	firstAt         time.Time
	last            time.Duration
	hasFirst, clock bool

	// frames holds the last frame that nobody read yet.
	frames chan *ggvd.Frame
	// failed is closed when the stream ends by itself, after err is
	// set.
	failed chan struct{}
	err    error
	closed atomic.Bool
	done   chan struct{}

	// dmabuf says that frames in GPU memory were asked for. Such a
	// frame keeps its buffer, and back holds the buffers of frames
	// that were released, for the goroutine of the stream to give to
	// the library again. Once ended is set there is nothing to give
	// them to.
	dmabuf bool
	// refused says that the offer of GPU memory failed, and memory
	// that the stream is connected for mapped memory. Both belong to
	// the goroutine of the stream.
	refused, memory bool
	// What the node said of its formats, while it is asked.
	peerLinear, peerDone bool
	peerSeq              int32
	mu                   sync.Mutex
	back                 []uintptr
	lent                 int
	ended                bool
	// gone counts, for the address of a buffer, how many buffers the
	// library has taken away there: a frame of one that is gone has
	// nothing to give back.
	gone map[uintptr]int
}

// openStream starts taking the video of a node. fd is a connection to
// PipeWire that the stream takes over, as the portal gives one, or -1 for
// the PipeWire of the session.
func openStream(fd int, node uint32, dmabuf bool) (*stream, error) {
	p, err := loadPipeWire()
	if err != nil {
		return nil, err
	}
	s := &stream{p: p, dmabuf: dmabuf, frames: make(chan *ggvd.Frame, 1), failed: make(chan struct{}), done: make(chan struct{})}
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
	// struct pw_loop has its control interface third, and that has the
	// functions and their data after its type and version.
	control := *(*unsafe.Pointer)(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&s.loop)), 16))
	funcs := *(*unsafe.Pointer)(unsafe.Add(control, 16))
	data := *(*uintptr)(unsafe.Add(control, 24))
	enter := *(*uintptr)(unsafe.Add(funcs, 24))
	leave := *(*uintptr)(unsafe.Add(funcs, 32))
	iterate := *(*uintptr)(unsafe.Add(funcs, 40))
	dl.Call(enter, data)
	defer dl.Call(leave, data)

	// GPU memory is asked for where the node has it. See peer_linux.go.
	if s.dmabuf && !s.peerOffersDMABuf(node, iterate, data) {
		s.memory = true
	}
	if err := s.connect(node); err != nil {
		started <- err
		return
	}
	started <- nil
	for !s.closed.Load() && s.err == nil {
		if s.refused {
			// Nothing gave video in GPU memory: a new stream takes
			// memory that is mapped. What the library still has to
			// say of the old one is not heard.
			s.refused, s.memory = false, true
			dl.Call(p.streamDestroy, s.stream)
			s.stream = 0
			for until := time.Now().Add(150 * time.Millisecond); time.Now().Before(until); {
				dl.Call(iterate, data, 20)
			}
			if s.err = s.connect(node); s.err != nil {
				break
			}
		}
		// Close is seen within this long, and a buffer that a frame
		// gave back goes to the library sooner: what sends the video
		// has few.
		wait := uintptr(50)
		if s.giveBack() > 0 {
			wait = 4
		}
		dl.Call(iterate, data, wait)
	}
	if s.err != nil {
		close(s.failed)
	}
}

// connect makes the stream and connects it to the node, with what video
// it takes.
//
// GPU memory is offered alone, to a node that was found to have it, and
// mapped memory alone otherwise or after GPU memory was refused.
func (s *stream) connect(node uint32) error {
	p := s.p
	props := dl.Call(p.propertiesNewString, uintptr(unsafe.Pointer(cString("media.type=Video media.category=Capture media.role=Screen"))))
	// The stream takes the properties over.
	if s.stream = dl.Call(p.streamNew, s.core, uintptr(unsafe.Pointer(cString("ggvd"))), props); s.stream == 0 {
		return errors.New("portal: pw_stream_new failed")
	}
	s.hook = new([48]byte)
	dl.Call(p.streamAddListener, s.stream, uintptr(unsafe.Pointer(s.hook)), uintptr(unsafe.Pointer(p.events)), s.id)
	format := enumFormat()
	if s.dmabuf && !s.memory {
		format = enumFormatDMA()
	}
	params := [1]unsafe.Pointer{unsafe.Pointer(&format[0])}
	r := int32(dl.Call(s.p.streamConnect, s.stream, 0, uintptr(node), streamFlags, uintptr(unsafe.Pointer(&params[0])), 1))
	runtime.KeepAlive(format)
	if r < 0 {
		return fmt.Errorf("portal: pw_stream_connect failed with %d", r)
	}
	return nil
}

func (s *stream) destroy() {
	p := s.p
	s.mu.Lock()
	s.ended, s.back = true, nil
	s.mu.Unlock()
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
	if s.dmabuf && !s.memory && !s.hasFormat {
		s.refused = true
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
	if f.dmabuf {
		buffers = buffersParamDMA()
	}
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
	// A frame in GPU memory keeps the buffer.
	kept := false
	defer func() {
		if !kept {
			dl.Call(s.p.streamQueueBuffer, s.stream, newest)
		}
	}()
	if !s.hasFormat {
		return
	}
	if s.format.dmabuf {
		if f := s.lend(newest); f != nil {
			kept = true
			s.deliver(f)
		}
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
	s.deliver(f)
}

// DMA_BUF_IOCTL_SYNC, and its flags: reading begins, reading ends.
const (
	dmabufSync      = 0x40086200
	dmabufSyncStart = 1
	dmabufSyncEnd   = 1 | 4
)

// lend makes a frame of a buffer that is a DMA-BUF, without a copy. The
// frame has a descriptor of its own for the memory, and the memory
// mapped to be read, and the buffer goes back to the library when the
// frame is released. It returns nil for a buffer that is no frame.
func (s *stream) lend(pwBuffer uintptr) *ggvd.Frame {
	buf := *(*unsafe.Pointer)(*(*unsafe.Pointer)(unsafe.Pointer(&pwBuffer)))
	nMetas, nDatas := *(*uint32)(buf), *(*uint32)(unsafe.Add(buf, 4))
	if nDatas != 1 {
		return nil
	}
	// struct spa_data: the type, flags, the descriptor at 8, and the
	// chunk at 32.
	d := *(*unsafe.Pointer)(unsafe.Add(buf, 16))
	chunk := *(*unsafe.Pointer)(unsafe.Add(d, 32))
	if *(*uint32)(d) != dataDmaBuf || chunk == nil {
		return nil
	}
	fd := *(*int64)(unsafe.Add(d, 8))
	offset, size := int(*(*uint32)(chunk)), int(*(*uint32)(unsafe.Add(chunk, 4)))
	stride, flags := int(*(*int32)(unsafe.Add(chunk, 8))), *(*int32)(unsafe.Add(chunk, 12))
	w, h := s.format.width, s.format.height
	if flags&1 != 0 || size == 0 || fd < 0 || stride < 4*w || stride > 1<<20 || offset < 0 || offset > 1<<30 {
		return nil
	}
	pts, corrupted := s.header(buf, nMetas)
	if corrupted {
		return nil
	}
	own, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	f := &ggvd.Frame{Format: s.format.format, Width: w, Height: h, PTS: pts}
	f.DMABuf = &ggvd.DMABuf{
		FourCC: s.format.format.FourCC(), Modifier: s.format.modifier,
		Planes: []ggvd.DMABufPlane{{FD: own, Offset: uint32(offset), Stride: uint32(stride)}},
	}
	// Linear memory is read as it is. A device that does not map it
	// gives frames in GPU memory alone.
	var mapped []byte
	if s.format.modifier == modifierLinear {
		if mapped, err = unix.Mmap(own, 0, offset+stride*h, unix.PROT_READ, unix.MAP_SHARED); err == nil {
			start := uint64(dmabufSyncStart)
			unix.Syscall(unix.SYS_IOCTL, uintptr(own), dmabufSync, uintptr(unsafe.Pointer(&start)))
			f.Planes[0] = ggvd.Plane{Data: mapped[offset:], Stride: stride}
		}
	}
	s.mu.Lock()
	s.lent++
	born := s.gone[pwBuffer]
	s.mu.Unlock()
	return f.OnRelease(func(*ggvd.Frame) {
		if mapped != nil {
			end := uint64(dmabufSyncEnd)
			unix.Syscall(unix.SYS_IOCTL, uintptr(own), dmabufSync, uintptr(unsafe.Pointer(&end)))
			unix.Munmap(mapped)
		}
		unix.Close(own)
		s.mu.Lock()
		s.lent--
		if !s.ended && s.gone[pwBuffer] == born {
			s.back = append(s.back, pwBuffer)
		}
		s.mu.Unlock()
	})
}

// removed is told that the library takes a buffer away, as when the
// video changes its size.
func (s *stream) removed(pwBuffer uintptr) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone == nil {
		s.gone = map[uintptr]int{}
	}
	s.gone[pwBuffer]++
	kept := s.back[:0]
	for _, b := range s.back {
		if b != pwBuffer {
			kept = append(kept, b)
		}
	}
	s.back = kept
}

// giveBack gives the library the buffers of frames that were released,
// and returns how many frames still have one. It runs on the goroutine
// of the stream.
func (s *stream) giveBack() int {
	s.mu.Lock()
	back, lent := s.back, s.lent
	s.back = nil
	s.mu.Unlock()
	for _, b := range back {
		dl.Call(s.p.streamQueueBuffer, s.stream, b)
	}
	return lent
}

// deliver hands a frame to whoever reads next. The frame nobody read
// makes way.
func (s *stream) deliver(f *ggvd.Frame) {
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
// The time is that of stamp.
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
		return s.stamp(*(*int64)(unsafe.Add(data, 8)), true), false
	}
	return s.stamp(0, false), false
}

// stamp gives a frame its time: that of its header, counted from the
// first frame, for as long as the headers have times that go forward,
// and the time of the clock since the first frame otherwise. What sends
// the video may leave the time out, or send zero every time.
func (s *stream) stamp(ns int64, has bool) time.Duration {
	now := time.Now()
	if !s.hasFirst {
		s.first, s.firstAt, s.hasFirst = ns, now, true
		s.clock = !has || ns < 0
		return 0
	}
	pts := now.Sub(s.firstAt)
	if !s.clock {
		if t := time.Duration(ns - s.first); has && t > s.last {
			pts = t
		} else {
			s.clock = true
		}
	}
	if pts <= s.last {
		pts = s.last + time.Microsecond
	}
	s.last = pts
	return pts
}

// close ends the stream and waits for its goroutine.
func (s *stream) close() {
	s.closed.Store(true)
	<-s.done
}
