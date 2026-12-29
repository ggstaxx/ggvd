//go:build linux

package portal

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	dbusprop "github.com/godbus/dbus/v5/prop"

	"github.com/ggstaxx/ggvd"
)

// fakePortal is a ScreenCast portal on a session bus of the test's own.
// It answers as xdg-desktop-portal does, picks for the user, and keeps
// what it was asked.
type fakePortal struct {
	t    *testing.T
	conn *dbus.Conn
	// answer is the response to Start: 0 for a choice, 1 for none.
	answer uint32
	// node is the PipeWire node of the stream, and remote makes the
	// connection to PipeWire that is handed out.
	node   uint32
	remote func() (*os.File, error)

	mu      sync.Mutex
	calls   []string
	sources map[string]dbus.Variant
	closed  bool
}

func (p *fakePortal) note(call string) {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
}

// respond sends the Response of a request after the call returned, as
// the portal does, and returns the path of the request.
func (p *fakePortal) respond(sender dbus.Sender, options map[string]dbus.Variant, code uint32, results map[string]dbus.Variant) dbus.ObjectPath {
	token, _ := options["handle_token"].Value().(string)
	name := strings.ReplaceAll(strings.TrimPrefix(string(sender), ":"), ".", "_")
	path := dbus.ObjectPath(portalPath + "/request/" + name + "/" + token)
	go func() {
		time.Sleep(10 * time.Millisecond)
		if err := p.conn.Emit(path, requestIface+".Response", code, results); err != nil {
			p.t.Error(err)
		}
	}()
	return path
}

func (p *fakePortal) CreateSession(sender dbus.Sender, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	p.note("CreateSession")
	return p.respond(sender, options, 0, map[string]dbus.Variant{
		"session_handle": dbus.MakeVariant(portalPath + "/session/test/1"),
	}), nil
}

func (p *fakePortal) SelectSources(sender dbus.Sender, session dbus.ObjectPath, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	p.note("SelectSources")
	p.mu.Lock()
	p.sources = options
	p.mu.Unlock()
	return p.respond(sender, options, 0, map[string]dbus.Variant{}), nil
}

type fakeStream struct {
	Node  uint32
	Props map[string]dbus.Variant
}

func (p *fakePortal) Start(sender dbus.Sender, session dbus.ObjectPath, parent string, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
	p.note("Start")
	results := map[string]dbus.Variant{}
	if p.answer == 0 {
		results["streams"] = dbus.MakeVariant([]fakeStream{{p.node, map[string]dbus.Variant{"source_type": dbus.MakeVariant(uint32(1))}}})
		results["restore_token"] = dbus.MakeVariant("the-next-token")
	}
	return p.respond(sender, options, p.answer, results), nil
}

func (p *fakePortal) OpenPipeWireRemote(session dbus.ObjectPath, options map[string]dbus.Variant) (dbus.UnixFD, *dbus.Error) {
	p.note("OpenPipeWireRemote")
	f, err := p.remote()
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	// The bus sends a copy; this one goes with the test.
	p.t.Cleanup(func() { f.Close() })
	return dbus.UnixFD(f.Fd()), nil
}

// fakeSession is the session object of the fake portal.
type fakeSession struct{ p *fakePortal }

func (s fakeSession) Close() *dbus.Error {
	s.p.mu.Lock()
	s.p.closed = true
	s.p.mu.Unlock()
	return nil
}

// startPortal runs a session bus for the test, with a fake portal on it,
// and points the test at it.
func startPortal(t *testing.T) *fakePortal {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon to run a bus of the test's own")
	}
	if _, err := loadPipeWire(); err != nil {
		t.Skip(err)
	}
	// A bus that starts no services: the session bus of a desktop would
	// start the real portal for the name the fake one takes.
	dir := t.TempDir()
	config := filepath.Join(dir, "bus.conf")
	err = os.WriteFile(config, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=`+filepath.Join(dir, "bus")+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(daemon, "--config-file="+config, "--nofork", "--nopidfile", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	address, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Skipf("dbus-daemon gave no address: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(address))

	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	p := &fakePortal{t: t, conn: conn}
	// A connection that nothing answers: PipeWire is not what these
	// tests are about, unless they say otherwise.
	p.remote = func() (*os.File, error) {
		a, b, err := socketPair()
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { b.Close() })
		return a, nil
	}
	if err := conn.Export(p, portalPath, screenCast); err != nil {
		t.Fatal(err)
	}
	if err := conn.Export(fakeSession{p}, portalPath+"/session/test/1", sessionIface); err != nil {
		t.Fatal(err)
	}
	_, err = dbusprop.Export(conn, portalPath, dbusprop.Map{screenCast: {
		"AvailableSourceTypes": {Value: uint32(Screens | Windows)},
		"AvailableCursorModes": {Value: uint32(cursorHidden | cursorInFrame)},
		"version":              {Value: uint32(5)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := conn.RequestName(portalName, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("the name of the portal: %v, %v", reply, err)
	}
	return p
}

func socketPair() (*os.File, *os.File, error) {
	dir, err := os.MkdirTemp("", "ggvd")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "s")})
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	a, err := net.DialUnix("unix", nil, l.Addr().(*net.UnixAddr))
	if err != nil {
		return nil, nil, err
	}
	defer a.Close()
	b, err := l.AcceptUnix()
	if err != nil {
		return nil, nil, err
	}
	defer b.Close()
	fa, err := a.File()
	if err != nil {
		return nil, nil, err
	}
	fb, err := b.File()
	if err != nil {
		fa.Close()
		return nil, nil, err
	}
	return fa, fb, nil
}

func TestOpenAsksThePortal(t *testing.T) {
	p := startPortal(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	src, err := Open(ctx, Options{Kinds: Screens, Cursor: true, RestoreToken: "the-last-token"})
	if err != nil {
		t.Fatal(err)
	}
	if got := src.RestoreToken(); got != "the-next-token" {
		t.Errorf("the token is %q", got)
	}
	p.mu.Lock()
	if got := fmt.Sprint(p.calls); got != "[CreateSession SelectSources Start OpenPipeWireRemote]" {
		t.Errorf("the portal was called %s", got)
	}
	for key, want := range map[string]any{"types": uint32(Screens), "multiple": false, "cursor_mode": uint32(cursorInFrame), "restore_token": "the-last-token", "persist_mode": uint32(2)} {
		if got := p.sources[key].Value(); got != want {
			t.Errorf("SelectSources had %s = %v, want %v", key, got, want)
		}
	}
	p.mu.Unlock()

	// Nothing sends frames: the read ends with its context.
	short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	if _, err := src.ReadFrame(short); err == nil {
		t.Error("a frame from a PipeWire that is not there")
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	if !p.closed {
		t.Error("the session was not closed")
	}
	p.mu.Unlock()
	if _, err := src.ReadFrame(ctx); !errors.Is(err, ggvd.ErrClosed) {
		t.Errorf("ReadFrame after Close: %v", err)
	}
}

func TestOpenWhenTheUserPicksNothing(t *testing.T) {
	p := startPortal(t)
	p.answer = 1
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := Open(ctx, Options{}); !errors.Is(err, ErrCancelled) {
		t.Fatalf("Open gave %v", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if got := p.sources["types"].Value(); got != uint32(Screens|Windows) {
		t.Errorf("SelectSources had types = %v", got)
	}
	if _, ok := p.sources["restore_token"]; ok {
		t.Error("a token that was not given was sent")
	}
	if !p.closed {
		t.Error("the session was not closed")
	}
}

func TestOpenWithoutAPortal(t *testing.T) {
	p := startPortal(t)
	// The bus stays, and the portal leaves it.
	p.conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := Open(ctx, Options{}); !errors.Is(err, ggvd.ErrUnavailable) {
		t.Fatalf("Open gave %v", err)
	}
}

// With GGVD_TEST_PIPEWIRE_NODE, the fake portal hands out the PipeWire
// of the session and that node, and frames come: all but the real
// portal and its dialog.
func TestOpenReadsFrames(t *testing.T) {
	node, err := strconv.Atoi(os.Getenv("GGVD_TEST_PIPEWIRE_NODE"))
	if err != nil {
		t.Skip("GGVD_TEST_PIPEWIRE_NODE names no node")
	}
	p := startPortal(t)
	p.node = uint32(node)
	p.remote = func() (*os.File, error) {
		conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "pipewire-0")})
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return conn.File()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	src, err := Open(ctx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for n := range 5 {
		f, err := src.ReadFrame(ctx)
		if err != nil {
			t.Fatalf("frame %d: %v", n, err)
		}
		if err := f.Check(); err != nil {
			t.Fatal(err)
		}
		t.Logf("frame %d: %v %dx%d at %v", n, f.Format, f.Width, f.Height, f.PTS)
		f.Release()
	}
}

// With GGVD_TEST_PORTAL=1 the real portal is asked, which shows its
// dialog: a person has to pick. What they picked is read for a moment,
// and nothing of its pictures is kept or printed but their size.
func TestRealPortal(t *testing.T) {
	if os.Getenv("GGVD_TEST_PORTAL") != "1" {
		t.Skip("GGVD_TEST_PORTAL=1 asks the real portal, which needs a person to pick")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	src, err := Open(ctx, Options{Cursor: true, Persist: true})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	t.Logf("a restore token was given: %v", src.RestoreToken() != "")
	read, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	for n := range 10 {
		f, err := src.ReadFrame(read)
		if err != nil {
			// A screen that does not change has no more frames.
			if n > 0 && errors.Is(err, context.DeadlineExceeded) {
				break
			}
			t.Fatalf("frame %d: %v", n, err)
		}
		if err := f.Check(); err != nil {
			t.Fatal(err)
		}
		t.Logf("frame %d: %v %dx%d at %v", n, f.Format, f.Width, f.Height, f.PTS)
		f.Release()
	}
}
