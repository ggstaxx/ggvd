//go:build linux

package portal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"

	"github.com/ggstaxx/ggvd"
)

const (
	portalName    = "org.freedesktop.portal.Desktop"
	portalPath    = "/org/freedesktop/portal/desktop"
	screenCast    = "org.freedesktop.portal.ScreenCast"
	requestIface  = "org.freedesktop.portal.Request"
	sessionIface  = "org.freedesktop.portal.Session"
	cursorHidden  = 1
	cursorInFrame = 2
)

// Source is the screen or window the user picked. It implements
// ggvd.Source.
type Source struct {
	conn    *dbus.Conn
	session dbus.ObjectPath
	stream  *stream
	token   string
	closed  atomic.Bool
	once    sync.Once
}

var _ ggvd.Source = (*Source)(nil)

// tokens count the requests of the process, for names of their own.
var tokens atomic.Uint64

// Open shows the dialog of the desktop, waits for the user to pick, and
// starts capturing what they picked. The context bounds the wait. The
// error is ErrCancelled when the user picked nothing, and wraps
// ggvd.ErrUnavailable on a system without the portal or without
// PipeWire.
func Open(ctx context.Context, o Options) (*Source, error) {
	// The library first: without it the dialog would be for nothing.
	if _, err := loadPipeWire(); err != nil {
		return nil, err
	}
	// A connection of its own: the portal ends the session when the
	// connection that asked for it goes.
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(context.WithoutCancel(ctx)))
	if err != nil {
		return nil, fmt.Errorf("portal: %w: no session bus: %w", ggvd.ErrUnavailable, err)
	}
	s := &Source{conn: conn}
	if err := s.start(ctx, o); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// request calls a method of the portal that answers with a Response
// signal on a request object, and waits for it. args are the arguments
// before the options, to which the name of the request is added.
func (s *Source) request(ctx context.Context, method string, options map[string]dbus.Variant, args ...any) (map[string]dbus.Variant, error) {
	// The request object is named ahead of the call, so that its
	// answer cannot come before anyone listens.
	token := fmt.Sprintf("ggvd%d", tokens.Add(1))
	sender := strings.ReplaceAll(strings.TrimPrefix(s.conn.Names()[0], ":"), ".", "_")
	path := dbus.ObjectPath(portalPath + "/request/" + sender + "/" + token)
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(path), dbus.WithMatchInterface(requestIface), dbus.WithMatchMember("Response")}
	signals := make(chan *dbus.Signal, 4)
	s.conn.Signal(signals)
	defer s.conn.RemoveSignal(signals)
	if err := s.conn.AddMatchSignalContext(ctx, match...); err != nil {
		return nil, fmt.Errorf("portal: %w", err)
	}
	defer s.conn.RemoveMatchSignal(match...)

	options["handle_token"] = dbus.MakeVariant(token)
	var handle dbus.ObjectPath
	call := s.conn.Object(portalName, portalPath).CallWithContext(ctx, screenCast+"."+method, 0, append(args, options)...)
	if err := call.Store(&handle); err != nil {
		var dErr dbus.Error
		if errors.As(err, &dErr) && (dErr.Name == "org.freedesktop.DBus.Error.ServiceUnknown" || dErr.Name == "org.freedesktop.DBus.Error.UnknownMethod" || dErr.Name == "org.freedesktop.DBus.Error.UnknownInterface") {
			return nil, fmt.Errorf("portal: %w: the desktop has no ScreenCast portal: %w", ggvd.ErrUnavailable, err)
		}
		return nil, fmt.Errorf("portal: %s: %w", method, err)
	}
	for {
		select {
		case sig, ok := <-signals:
			if !ok {
				return nil, errors.New("portal: the session bus went away")
			}
			// Portals before 0.9 named the request otherwise: the
			// handle they returned is what to go by.
			if sig.Name != requestIface+".Response" || sig.Path != path && sig.Path != handle {
				continue
			}
			var code uint32
			var results map[string]dbus.Variant
			if err := dbus.Store(sig.Body, &code, &results); err != nil {
				return nil, fmt.Errorf("portal: %s: %w", method, err)
			}
			switch code {
			case 0:
				return results, nil
			case 1:
				return nil, ErrCancelled
			}
			return nil, fmt.Errorf("portal: %s was refused", method)
		case <-ctx.Done():
			// The dialog goes with its request.
			s.conn.Object(portalName, path).Call(requestIface+".Close", dbus.FlagNoReplyExpected)
			return nil, ctx.Err()
		}
	}
}

func (s *Source) start(ctx context.Context, o Options) error {
	desktop := s.conn.Object(portalName, portalPath)

	results, err := s.request(ctx, "CreateSession", map[string]dbus.Variant{
		"session_handle_token": dbus.MakeVariant(fmt.Sprintf("ggvd%d", tokens.Add(1))),
	})
	if err != nil {
		return err
	}
	handle, _ := results["session_handle"].Value().(string)
	if handle == "" {
		return errors.New("portal: CreateSession gave no session")
	}
	s.session = dbus.ObjectPath(handle)

	kinds := uint32(o.Kinds)
	if kinds == 0 {
		kinds = uint32(Screens | Windows)
	}
	if v, err := desktop.GetProperty(screenCast + ".AvailableSourceTypes"); err == nil {
		if have, ok := v.Value().(uint32); ok {
			if kinds &= have; kinds == 0 {
				return fmt.Errorf("portal: %w: the desktop does not capture what was asked for", ggvd.ErrUnavailable)
			}
		}
	}
	version := uint32(1)
	if v, err := desktop.GetProperty(screenCast + ".version"); err == nil {
		version, _ = v.Value().(uint32)
	}
	sources := map[string]dbus.Variant{
		"types":    dbus.MakeVariant(kinds),
		"multiple": dbus.MakeVariant(false),
	}
	// The cursor and the tokens came with later versions, which refuse
	// nothing they know; older ones may refuse what they do not.
	if version >= 2 {
		mode := uint32(cursorHidden)
		if o.Cursor {
			mode = cursorInFrame
		}
		if v, err := desktop.GetProperty(screenCast + ".AvailableCursorModes"); err == nil {
			if have, ok := v.Value().(uint32); ok && have&mode == 0 {
				mode = 0
			}
		}
		if mode != 0 {
			sources["cursor_mode"] = dbus.MakeVariant(mode)
		}
	}
	if version >= 4 {
		if o.RestoreToken != "" {
			sources["restore_token"] = dbus.MakeVariant(o.RestoreToken)
		}
		if o.Persist || o.RestoreToken != "" {
			// 2: until the user takes the permission back.
			sources["persist_mode"] = dbus.MakeVariant(uint32(2))
		}
	}
	if _, err := s.request(ctx, "SelectSources", sources, s.session); err != nil {
		return err
	}

	// This is where the dialog shows.
	results, err = s.request(ctx, "Start", map[string]dbus.Variant{}, s.session, "")
	if err != nil {
		return err
	}
	s.token, _ = results["restore_token"].Value().(string)
	var streams []struct {
		Node  uint32
		Props map[string]dbus.Variant
	}
	if v, ok := results["streams"]; ok {
		if err := v.Store(&streams); err != nil {
			return fmt.Errorf("portal: the streams of Start: %w", err)
		}
	}
	if len(streams) == 0 {
		return errors.New("portal: Start gave no stream")
	}

	var fd dbus.UnixFD
	if err := desktop.CallWithContext(ctx, screenCast+".OpenPipeWireRemote", 0, s.session, map[string]dbus.Variant{}).Store(&fd); err != nil {
		return fmt.Errorf("portal: OpenPipeWireRemote: %w", err)
	}
	// The stream takes the connection over.
	s.stream, err = openStream(int(fd), streams[0].Node, o.DMABuf)
	return err
}

// ReadFrame waits for the next frame, and lends it. A screen has a frame
// when it changes. A frame that was not read when the next came is
// dropped.
func (s *Source) ReadFrame(ctx context.Context) (*ggvd.Frame, error) {
	if s.closed.Load() {
		return nil, ggvd.ErrClosed
	}
	select {
	case f := <-s.stream.frames:
		return f, nil
	case <-s.stream.failed:
		return nil, s.stream.err
	case <-s.stream.done:
		return nil, ggvd.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// RestoreToken is the token that names what the user picked, for
// Options.RestoreToken of a later Open, or empty when the desktop gave
// none.
func (s *Source) RestoreToken() string { return s.token }

// Close ends the capture, and the desktop's sign that the screen is
// shared.
func (s *Source) Close() error {
	s.once.Do(func() {
		s.closed.Store(true)
		if s.stream != nil {
			s.stream.close()
		}
		if s.session != "" {
			s.conn.Object(portalName, s.session).Call(sessionIface+".Close", 0)
		}
		s.conn.Close()
	})
	return nil
}
