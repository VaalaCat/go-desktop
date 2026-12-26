//go:build linux && !android

package portal

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/wayland/portal/internal/pipewire"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/internal/framestore"
	"github.com/godbus/dbus/v5"
)

func TestParsePortalResponse(t *testing.T) {
	props := map[string]dbus.Variant{
		"session_handle": dbus.MakeVariant(dbus.ObjectPath(string(objectPath) + "/session/test/s")),
		"streams":        dbus.MakeVariant([]streamDesc{{Node: 77, Properties: map[string]dbus.Variant{"logical_size": dbus.MakeVariant(struct{ X, Y int32 }{800, 600})}}}),
	}
	result, e := parseResponse([]any{uint32(0), props})
	if e != nil {
		t.Fatal(e)
	}
	h, e := parseHandle(result)
	if e != nil || !h.IsValid() {
		t.Fatal(h, e)
	}
	s, e := parseStream(result)
	if e != nil || s.Node != 77 || sizeOf(s.Properties) != image.Pt(800, 600) {
		t.Fatal(s, e)
	}
	for _, bad := range [][]any{nil, {uint32(1), props}, {uint32(2), props}, {0, props}, {uint32(0), nil}} {
		if _, e = parseResponse(bad); e == nil {
			t.Fatalf("accepted malformed/denied response %#v", bad)
		}
	}
	if ds, e := NewProvider(Options{}).ListDisplays(context.Background()); !errors.Is(e, ErrSelectThroughPortal) || len(ds) != 0 {
		t.Fatal(ds, e)
	}
}
func testCapture() *captured {
	return &captured{store: framestore.NewStore(128), max: 128, cursorMode: cursorMetadata, cursorChange: make(chan struct{}), failed: make(chan struct{}), done: make(chan struct{}), stop: make(chan struct{})}
}
func TestPipeWireFrameAdapter(t *testing.T) {
	ctx := context.Background()
	d := testCapture()
	// RGBA borrowed layout, row padding, missing padding after last row.
	pix := make([]byte, 4*4+4*3)
	pix[0] = 255
	pix[3] = 255
	f := &pipewire.Frame{Width: 3, Height: 2, Stride: 16, Format: pipewire.FormatRGBA, Data: pix}
	d.onFrame(f)
	a, ch, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(a.Buffer.Row(0, 0, 1), []byte{0, 0, 255, 255}) {
		t.Fatal(a.Buffer.Row(0, 0, 1))
	}
	pix[16+4+1] = 240
	f.Damage = []image.Rectangle{image.Rect(1, 1, 2, 2)}
	d.onFrame(f)
	select {
	case <-ch:
	default:
		t.Fatal("damage did not notify")
	}
	b, pixelCh, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if b.Sequence != a.Sequence+1 || b.DamageBase != a.Sequence || !bytes.Equal(b.Buffer.Row(1, 1, 1), []byte{0, 240, 0, 255}) {
		t.Fatal("damage or channel wrong", b)
	}
	if a.Buffer.Row(1, 1, 1)[1] != 0 {
		t.Fatal("borrowed pixels mutated old snapshot")
	}
	f.Data = nil
	f.Damage = nil
	f.Cursor = &pipewire.Cursor{Visible: true, X: 1, Y: 1, Width: 1, Height: 1, Bitmap: []byte{2, 3, 4, 128}}
	d.onFrame(f)
	cur, curCh, e := d.CursorSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if !cur.Visible || cur.ShapeID != 1 || !bytes.Equal(cur.Shape.Pix, []byte{4, 3, 2, 128}) {
		t.Fatal("cursor adapter", cur)
	}
	f.Cursor = &pipewire.Cursor{Visible: true, X: 2, Y: 1}
	d.onFrame(f)
	select {
	case <-curCh:
	default:
		t.Fatal("cursor movement missed")
	}
	cur2, _, _ := d.CursorSnapshot(ctx)
	if cur2.ShapeID != cur.ShapeID || cur2.Shape != cur.Shape || cur2.Position != image.Pt(2, 1) {
		t.Fatal("cursor shape reallocated")
	}
	select {
	case <-pixelCh:
		t.Fatal("cursor-only update published pixels")
	default:
	}
	f.Data = pix[:2]
	d.onFrame(f)
	if _, _, e = d.Snapshot(ctx); e == nil {
		t.Fatal("invalid frame accepted")
	}
}

type fakeStream struct{ closes atomic.Int32 }

func (f *fakeStream) Close() error          { f.closes.Add(1); return nil }
func (f *fakeStream) Err() error            { return nil }
func (f *fakeStream) Done() <-chan struct{} { return nil }
func TestRevocationClose(t *testing.T) {
	d := testCapture()
	d.session = &session{handle: dbus.ObjectPath(string(objectPath) + "/session/mock/id"), signals: make(chan *dbus.Signal, 1)}
	s := &fakeStream{}
	d.stream = s
	go d.monitor()
	d.session.signals <- &dbus.Signal{Path: d.session.handle, Name: ifaceSession + ".Closed"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case <-d.done:
	case <-ctx.Done():
		t.Fatal("revocation did not terminate")
	}
	if _, _, e := d.Snapshot(ctx); e == nil {
		t.Fatal("revocation not propagated")
	}
	d.Close()
	d.Close()
	if s.closes.Load() != 1 {
		t.Fatal("stream close not idempotent", s.closes.Load())
	}
}

// Real isolated D-Bus daemon transports actual method calls and responses
// against a mock consent service. This does NOT test a real compositor
// portal UI or passing the Unix PipeWire FD. No host user bus is accessed.
func mockBus(t *testing.T) (*dbus.Conn, *dbus.Conn) {
	t.Helper()
	bin, e := exec.LookPath("dbus-daemon")
	if e != nil {
		t.Skip("optional dbus-daemon fixture missing")
	}
	if os.Getenv("GO_DESKTOP_PORTAL_DBUS_TEST") == "" {
		t.Skip("set GO_DESKTOP_PORTAL_DBUS_TEST to launch disposable loopback D-Bus")
	}
	conf := filepath.Join(t.TempDir(), "bus.conf")
	xml := `<busconfig><type>session</type><listen>tcp:host=127.0.0.1,port=0</listen><auth>ANONYMOUS</auth><allow_anonymous/><policy context="default"><allow send_destination="*" eavesdrop="true"/><allow eavesdrop="true"/><allow own="*"/></policy></busconfig>`
	if e = os.WriteFile(conf, []byte(xml), 0600); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(bin, "--nofork", "--config-file="+conf, "--print-address=1")
	out, e := cmd.StdoutPipe()
	if e != nil {
		t.Fatal(e)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if stderr.Len() > 0 {
			t.Log(stderr.String())
		}
	})
	address, e := bufio.NewReader(out).ReadString('\n')
	if e != nil {
		t.Fatal(e)
	}
	address = strings.TrimSpace(address)
	a, e := dbus.Connect(address, dbus.WithAuth(dbus.AuthAnonymous()))
	if e != nil {
		t.Fatal(e)
	}
	b, e := dbus.Connect(address, dbus.WithAuth(dbus.AuthAnonymous()))
	if e != nil {
		a.Close()
		t.Fatal(e)
	}
	t.Cleanup(func() { a.Close(); b.Close() })
	if reply, e := a.RequestName(busName, dbus.NameFlagDoNotQueue); e != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal(reply, e)
	}
	return a, b
}
func TestDBusConsentSequence(t *testing.T) {
	service, client := mockBus(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, e := sessionFromConn(ctx, client)
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	var stages atomic.Int32
	var closed atomic.Int32
	var sessionClosed atomic.Int32
	var clipRequested, clipSet, clipDone atomic.Int32
	handle := dbus.ObjectPath(string(objectPath) + "/session/test/grant")
	output := streamDesc{Node: 42, Properties: map[string]dbus.Variant{"size": dbus.MakeVariant(struct{ X, Y int32 }{320, 240}), "source_type": dbus.MakeVariant(sourceVirtual)}}
	props := func(iface, name string) (dbus.Variant, *dbus.Error) {
		switch iface + "." + name {
		case ifaceSC + ".AvailableSourceTypes":
			return dbus.MakeVariant(uint32(5)), nil
		case ifaceClipboard + ".version":
			return dbus.MakeVariant(uint32(1)), nil
		case ifaceSC + ".AvailableCursorModes":
			return dbus.MakeVariant(uint32(7)), nil
		case ifaceRD + ".AvailableDeviceTypes":
			return dbus.MakeVariant(uint32(3)), nil
		}
		return dbus.Variant{}, dbus.MakeFailedError(fmt.Errorf("unexpected property"))
	}
	if e = service.ExportMethodTable(map[string]any{"Get": props}, objectPath, "org.freedesktop.DBus.Properties"); e != nil {
		t.Fatal(e)
	}
	response := func(sender dbus.Sender, opts map[string]dbus.Variant, result map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		tok, _ := opts["handle_token"].Value().(string)
		if tok == "" {
			return "", dbus.MakeFailedError(fmt.Errorf("handle token missing"))
		}
		path := requestPath(string(sender), tok)
		if err := service.Emit(path, ifaceRequest+".Response", uint32(0), result); err != nil {
			return "", dbus.MakeFailedError(err)
		}
		stages.Add(1)
		return path, nil
	}
	create := func(sender dbus.Sender, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		return response(sender, o, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(handle)})
	}
	devices := func(sender dbus.Sender, h dbus.ObjectPath, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		if h != handle || o["types"].Value() != uint32(3) || o["persist_mode"].Value() != nil || o["restore_token"].Value() != nil {
			return "", dbus.MakeFailedError(fmt.Errorf("invalid consent scope"))
		}
		return response(sender, o, map[string]dbus.Variant{})
	}
	sources := func(sender dbus.Sender, h dbus.ObjectPath, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		if h != handle || o["types"].Value() != sourceVirtual || o["cursor_mode"].Value() != uint32(4) || o["multiple"].Value() != false {
			return "", dbus.MakeFailedError(fmt.Errorf("invalid source request"))
		}
		return response(sender, o, map[string]dbus.Variant{})
	}
	start := func(sender dbus.Sender, h dbus.ObjectPath, parent string, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		if h != handle || parent != "wayland:fixture" {
			return "", dbus.MakeFailedError(fmt.Errorf("invalid start"))
		}
		if clipRequested.Load() != 1 {
			return "", dbus.MakeFailedError(fmt.Errorf("clipboard request missing before Start"))
		}
		sig := ownerSignal(handle, false, mimeUTF8)
		if e := service.Emit(objectPath, sig.Name, sig.Body...); e != nil {
			return "", dbus.MakeFailedError(e)
		}
		return response(sender, o, map[string]dbus.Variant{"streams": dbus.MakeVariant([]streamDesc{output}), "devices": dbus.MakeVariant(uint32(3)), "clipboard_enabled": dbus.MakeVariant(true)})
	}
	wait := func(sender dbus.Sender, o map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
		path := requestPath(string(sender), o["handle_token"].Value().(string))
		_ = service.ExportMethodTable(map[string]any{"Close": func() *dbus.Error { closed.Add(1); return nil }}, path, ifaceRequest)
		return path, nil
	}
	if e = service.ExportMethodTable(map[string]any{"CreateSession": create, "SelectDevices": devices, "Start": start, "Wait": wait}, objectPath, ifaceRD); e != nil {
		t.Fatal(e)
	}
	if e = service.ExportMethodTable(map[string]any{"SelectSources": sources}, objectPath, ifaceSC); e != nil {
		t.Fatal(e)
	}
	if e = service.ExportMethodTable(map[string]any{
		"RequestClipboard": func(h dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
			if h != handle || stages.Load() != 3 || len(o) != 0 {
				return dbus.MakeFailedError(fmt.Errorf("invalid clipboard request timing"))
			}
			clipRequested.Add(1)
			return nil
		},
		"SetSelection": func(h dbus.ObjectPath, o map[string]dbus.Variant) *dbus.Error {
			m, _ := o["mime_types"].Value().([]string)
			if h != handle || len(m) != 2 || m[0] != mimeUTF8 || m[1] != mimePNG {
				return dbus.MakeFailedError(fmt.Errorf("invalid clipboard selection"))
			}
			clipSet.Add(1)
			return nil
		},
		"SelectionWriteDone": func(h dbus.ObjectPath, serial uint32, ok bool) *dbus.Error {
			if h != handle || serial != 1234 || ok {
				return dbus.MakeFailedError(fmt.Errorf("invalid clipboard completion"))
			}
			clipDone.Add(1)
			return nil
		},
	}, objectPath, ifaceClipboard); e != nil {
		t.Fatal(e)
	}

	if e = service.ExportMethodTable(map[string]any{"Close": func() *dbus.Error { sessionClosed.Add(1); return nil }}, handle, ifaceSession); e != nil {
		t.Fatal(e)
	}
	chosen, mode, e := s.negotiate(ctx, Options{AllowInput: true, AllowClipboard: true, RequireIndependentCursor: true, ParentWindow: "wayland:fixture"}, true)
	if e != nil || chosen.Node != 42 || mode != cursorMetadata || stages.Load() != 4 || sizeOf(chosen.Properties) != image.Pt(320, 240) {
		t.Fatal(chosen, mode, stages.Load(), e)
	}
	if !s.clipboardGranted || len(s.pendingClipboard) != 1 || s.pendingClipboard[0].Name != ifaceClipboard+".SelectionOwnerChanged" {
		t.Fatal("early clipboard event/grant lost")
	}
	api := dbusClipboard{s}
	if e = api.set(ctx, []string{mimeUTF8, mimePNG}); e != nil || clipSet.Load() != 1 {
		t.Fatal("actual D-Bus SetSelection failed", e)
	}
	if e = api.done(ctx, 1234, false); e != nil || clipDone.Load() != 1 {
		t.Fatal("actual D-Bus SelectionWriteDone failed", e)
	}
	short, cancelShort := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancelShort()
	if _, e = s.request(short, ifaceRD+".Wait", map[string]dbus.Variant{}); !errors.Is(e, context.DeadlineExceeded) || closed.Load() != 1 {
		t.Fatal("pending consent not closed", e, closed.Load())
	}
	s.close()
	if sessionClosed.Load() != 1 {
		t.Fatal("session Close not sent exactly once", sessionClosed.Load())
	}
	t.Log("actual loopback D-Bus transport: CreateSession → SelectDevices → SelectSources(VIRTUAL) → RequestClipboard → Start grant; early clipboard/Response signals, SetSelection, WriteDone, canceled Request.Close verified")
}

func TestStrictPortalCursorSelection(t *testing.T) {
	for _, tc := range []struct {
		modes  uint32
		opt    Options
		want   uint32
		reject bool
	}{
		{7, Options{RequireIndependentCursor: true}, cursorMetadata, false},
		{3, Options{RequireIndependentCursor: true}, 0, true},
		{7, Options{RequireIndependentCursor: true, HideCursor: true}, 0, true},
		{3, Options{}, cursorEmbedded, false},
		{7, Options{HideCursor: true}, cursorHidden, false},
		{2, Options{HideCursor: true}, 0, true},
	} {
		got, e := selectCursorMode(tc.modes, tc.opt)
		if got != tc.want || (e != nil) != tc.reject {
			t.Fatalf("modes=%d opt=%+v got=%d err=%v", tc.modes, tc.opt, got, e)
		}
	}
}

func TestPortalRestoreToken(t *testing.T) {
	const oldToken, nextToken = "fixture-previous-grant", "fixture-next-grant"
	for _, tc := range []struct {
		name        string
		input       bool
		clipboard   bool
		version     uint32
		file        string
		wantRestore bool
		wantPersist bool
		attempts    int
		deny        bool
		methodError bool
	}{
		{name: "ScreenCast rotates its token", version: 4, wantPersist: true, attempts: 2},
		{name: "RemoteDesktop puts persistence on SelectDevices", input: true, version: 2, wantPersist: true, attempts: 2},
		{name: "clipboard only does not select devices", clipboard: true, file: "saved", version: 2, attempts: 1},
		{name: "disabled", version: 4, file: "disabled", attempts: 1},
		{name: "older ScreenCast", version: 3, file: "saved", attempts: 1},
		{name: "older RemoteDesktop", input: true, version: 1, file: "saved", attempts: 1},
		{name: "unreadable", version: 4, file: "directory", wantPersist: true, attempts: 1},
		{name: "insecure permissions", version: 4, file: "public", wantPersist: true, attempts: 1},
		{name: "expired token falls back inside the portal", version: 4, file: "saved", wantRestore: true, wantPersist: true, attempts: 1},
		{name: "denied consent is not retried", version: 4, file: "saved", wantRestore: true, wantPersist: true, attempts: 1, deny: true},
		{name: "method errors discard the rejected token", version: 4, file: "saved", wantRestore: true, wantPersist: true, attempts: 2, methodError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, client := mockBus(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			s, err := sessionFromConn(ctx, client)
			if err != nil {
				t.Fatal(err)
			}
			defer s.close()
			path := filepath.Join(t.TempDir(), "restore")
			switch tc.file {
			case "disabled":
				path = ""
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "saved", "public":
				perm := os.FileMode(0600)
				if tc.file == "public" {
					perm = 0644
				}
				if err := os.WriteFile(path, []byte(oldToken), perm); err != nil {
					t.Fatal(err)
				}
			}
			owner := ifaceSC
			if tc.input || tc.clipboard {
				owner = ifaceRD
			}
			var createCalls, startCalls atomic.Int32
			handle := dbus.ObjectPath(string(objectPath) + "/session/test/restore")
			respond := func(sender dbus.Sender, opts map[string]dbus.Variant, code uint32, result map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				request := requestPath(string(sender), opts["handle_token"].Value().(string))
				if err := service.Emit(request, ifaceRequest+".Response", code, result); err != nil {
					return "", dbus.MakeFailedError(err)
				}
				return request, nil
			}
			checkSelection := func(method string, sender dbus.Sender, h dbus.ObjectPath, opts map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				wantPersist := tc.wantPersist && method == owner
				var persist any
				if wantPersist {
					persist = uint32(2)
				}
				var saved any
				if wantPersist && (!tc.methodError && (tc.wantRestore || createCalls.Load() == 2) || tc.methodError && createCalls.Load() == 1) {
					saved = oldToken
				}
				if h != handle || opts["persist_mode"].Value() != persist || opts["restore_token"].Value() != saved {
					return "", dbus.MakeFailedError(errors.New("selection persistence options do not match"))
				}
				if method == ifaceRD && opts["types"].Value() != deviceKeyboard|devicePointer {
					return "", dbus.MakeFailedError(errors.New("incorrect device scope"))
				}
				if tc.methodError && saved != nil {
					return "", dbus.MakeFailedError(errors.New(oldToken))
				}
				return respond(sender, opts, 0, map[string]dbus.Variant{})
			}
			properties := func(iface, name string) (dbus.Variant, *dbus.Error) {
				switch iface + "." + name {
				case ifaceSC + ".AvailableSourceTypes":
					return dbus.MakeVariant(sourceMonitor), nil
				case ifaceSC + ".AvailableCursorModes":
					return dbus.MakeVariant(cursorMetadata), nil
				case ifaceRD + ".AvailableDeviceTypes":
					return dbus.MakeVariant(deviceKeyboard | devicePointer), nil
				case ifaceClipboard + ".version":
					return dbus.MakeVariant(uint32(1)), nil
				case owner + ".version":
					return dbus.MakeVariant(tc.version), nil
				}
				return dbus.Variant{}, dbus.MakeFailedError(errors.New("unexpected property"))
			}
			if err := service.ExportMethodTable(map[string]any{"Get": properties}, objectPath, "org.freedesktop.DBus.Properties"); err != nil {
				t.Fatal(err)
			}
			create := func(sender dbus.Sender, opts map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				createCalls.Add(1)
				return respond(sender, opts, 0, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(handle)})
			}
			start := func(sender dbus.Sender, h dbus.ObjectPath, parent string, opts map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				n := startCalls.Add(1)
				if tc.deny {
					return respond(sender, opts, 1, map[string]dbus.Variant{})
				}
				value := oldToken
				// A stale restore token is ignored by the portal. The fresh grant
				// returns its own token just as a successfully restored one does.
				if tc.wantRestore || n == 2 {
					value = nextToken
				}
				return respond(sender, opts, 0, map[string]dbus.Variant{
					"streams":           dbus.MakeVariant([]streamDesc{{Node: 42, Properties: map[string]dbus.Variant{"source_type": dbus.MakeVariant(sourceMonitor)}}}),
					"devices":           dbus.MakeVariant(deviceKeyboard | devicePointer),
					"restore_token":     dbus.MakeVariant(value),
					"clipboard_enabled": dbus.MakeVariant(tc.clipboard),
				})
			}
			screenCast := map[string]any{"SelectSources": func(sender dbus.Sender, h dbus.ObjectPath, opts map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				return checkSelection(ifaceSC, sender, h, opts)
			}}
			remoteDesktop := map[string]any{"SelectDevices": func(sender dbus.Sender, h dbus.ObjectPath, opts map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				if tc.clipboard && !tc.input {
					return "", dbus.MakeFailedError(errors.New("clipboard-only session must not select devices"))
				}
				return checkSelection(ifaceRD, sender, h, opts)
			}}
			methods := screenCast
			if tc.input || tc.clipboard {
				methods = remoteDesktop
			}
			methods["CreateSession"], methods["Start"] = create, start
			for _, api := range []struct {
				iface   string
				methods map[string]any
			}{{ifaceSC, screenCast}, {ifaceRD, remoteDesktop}} {
				if err := service.ExportMethodTable(api.methods, objectPath, api.iface); err != nil {
					t.Fatal(err)
				}
			}
			if tc.clipboard {
				request := func(dbus.ObjectPath, map[string]dbus.Variant) *dbus.Error { return nil }
				if err := service.ExportMethodTable(map[string]any{"RequestClipboard": request}, objectPath, ifaceClipboard); err != nil {
					t.Fatal(err)
				}
			}
			if err := service.ExportMethodTable(map[string]any{"Close": func() *dbus.Error { return nil }}, handle, ifaceSession); err != nil {
				t.Fatal(err)
			}
			for i := range tc.attempts {
				chosen, _, err := s.negotiate(ctx, Options{AllowInput: tc.input, AllowClipboard: tc.clipboard, RestoreTokenPath: path}, false)
				if tc.deny || tc.methodError && i == 0 {
					wantError := "portal: user canceled selection: " + desktop.ErrPermissionRequired.Error()
					if tc.methodError {
						wantError = "portal: session request failed"
					}
					if err == nil || err.Error() != wantError || createCalls.Load() != 1 {
						t.Fatal("negotiation did not preserve the expected safe error without retry")
					}
					contents, readErr := os.ReadFile(path)
					if tc.methodError {
						if !errors.Is(readErr, os.ErrNotExist) {
							t.Fatal("rejected token file was not removed")
						}
						continue
					}
					if readErr != nil || string(contents) != oldToken {
						t.Fatal("user denial changed the stored token")
					}
					break
				}
				if err != nil || chosen.Node != 42 {
					t.Fatal("consent did not produce a stream")
				}
				if tc.clipboard && !s.clipboardGranted {
					t.Fatal("clipboard-only session lost its grant")
				}
				if !tc.wantPersist || tc.file == "directory" {
					continue
				}
				want := oldToken
				if tc.wantRestore || i == 1 {
					want = nextToken
				}
				contents, err := os.ReadFile(path)
				if err != nil || string(contents) != want {
					t.Fatal("restore token was not saved or rotated")
				}
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("restore token file is not private")
				}
			}
		})
	}
}

func TestPortalOptionalRights(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		timeout, methodTimeout                             bool
		cursorModes, clipboardVersion, response            uint32
		requestError, clipboardGranted, input, inputDenied bool
	}{
		{name: "missing clipboard interface"},
		{name: "only hidden cursor supported", cursorModes: cursorHidden},
		{name: "input with missing clipboard interface", input: true},
		{name: "clipboard not granted", clipboardVersion: 1},
		{name: "clipboard request unavailable", clipboardVersion: 1, requestError: true},
		{name: "clipboard granted", clipboardVersion: 1, clipboardGranted: true},
		{name: "consent times out", timeout: true},
		{name: "Start method times out before assigning a handle", timeout: true, methodTimeout: true},
		{name: "capture denied", clipboardVersion: 1, response: 1},
		{name: "requested input denied", input: true, inputDenied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, client := mockBus(t)
			deadline := 3 * time.Second
			if tc.timeout {
				deadline = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			s, err := sessionFromConn(ctx, client)
			if err != nil {
				t.Fatal(err)
			}
			defer s.close()
			wantMode := tc.cursorModes
			if wantMode == 0 {
				wantMode = cursorEmbedded
			}
			handle := dbus.ObjectPath(string(objectPath) + "/session/test/optional")
			export := func(iface string, path dbus.ObjectPath, methods map[string]any) {
				t.Helper()
				if err := service.ExportMethodTable(methods, path, iface); err != nil {
					t.Fatal(err)
				}
			}
			export("org.freedesktop.DBus.Properties", objectPath, map[string]any{"Get": func(iface, name string) (dbus.Variant, *dbus.Error) {
				switch iface + "." + name {
				case ifaceSC + ".AvailableSourceTypes":
					return dbus.MakeVariant(sourceMonitor), nil
				case ifaceSC + ".AvailableCursorModes":
					return dbus.MakeVariant(wantMode), nil
				case ifaceRD + ".AvailableDeviceTypes":
					return dbus.MakeVariant(deviceKeyboard | devicePointer), nil
				case ifaceClipboard + ".version":
					if tc.clipboardVersion != 0 {
						return dbus.MakeVariant(tc.clipboardVersion), nil
					}
				}
				return dbus.Variant{}, dbus.MakeFailedError(errors.New("unavailable property"))
			}})
			respond := func(sender dbus.Sender, options map[string]dbus.Variant, code uint32, props map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				path := requestPath(string(sender), options["handle_token"].Value().(string))
				if err := service.Emit(path, ifaceRequest+".Response", code, props); err != nil {
					return "", dbus.MakeFailedError(err)
				}
				return path, nil
			}
			var starts, clipRequests atomic.Int32
			methodDone := make(chan struct{})
			defer close(methodDone)
			create := func(sender dbus.Sender, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				return respond(sender, options, 0, map[string]dbus.Variant{"session_handle": dbus.MakeVariant(handle)})
			}
			start := func(sender dbus.Sender, _ dbus.ObjectPath, _ string, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				starts.Add(1)
				if tc.methodTimeout {
					<-methodDone
				}
				if tc.timeout {
					return requestPath(string(sender), options["handle_token"].Value().(string)), nil
				}
				var devices uint32
				if tc.input && !tc.inputDenied {
					devices = deviceKeyboard | devicePointer
				}
				return respond(sender, options, tc.response, map[string]dbus.Variant{
					"streams":           dbus.MakeVariant([]streamDesc{{Node: 42, Properties: map[string]dbus.Variant{}}}),
					"clipboard_enabled": dbus.MakeVariant(tc.clipboardGranted), "devices": dbus.MakeVariant(devices),
				})
			}
			sc := map[string]any{"SelectSources": func(sender dbus.Sender, _ dbus.ObjectPath, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				if options["cursor_mode"].Value() != wantMode {
					return "", dbus.MakeFailedError(errors.New("supported cursor mode not requested"))
				}
				return respond(sender, options, 0, map[string]dbus.Variant{})
			}}
			rd := map[string]any{"SelectDevices": func(sender dbus.Sender, _ dbus.ObjectPath, options map[string]dbus.Variant) (dbus.ObjectPath, *dbus.Error) {
				if !tc.input {
					return "", dbus.MakeFailedError(errors.New("input requested without permission"))
				}
				return respond(sender, options, 0, map[string]dbus.Variant{})
			}}
			methods := sc
			if tc.input || tc.clipboardVersion != 0 {
				methods = rd
			}
			methods["CreateSession"], methods["Start"] = create, start
			export(ifaceSC, objectPath, sc)
			export(ifaceRD, objectPath, rd)
			export(ifaceSession, handle, map[string]any{"Close": func() *dbus.Error { return nil }})
			if tc.clipboardVersion != 0 {
				export(ifaceClipboard, objectPath, map[string]any{"RequestClipboard": func(dbus.ObjectPath, map[string]dbus.Variant) *dbus.Error {
					clipRequests.Add(1)
					if tc.requestError {
						return dbus.MakeFailedError(errors.New("clipboard unavailable"))
					}
					return nil
				}})
			}
			chosen, mode, err := s.negotiate(ctx, Options{AllowInput: tc.input, AllowClipboard: true, OptionalClipboard: true, AllowHiddenCursorFallback: true}, false)
			wantClipRequests := int32(0)
			if tc.clipboardVersion != 0 {
				wantClipRequests = 1
			}
			if starts.Load() != 1 || clipRequests.Load() != wantClipRequests {
				t.Fatalf("Start calls=%d, clipboard requests=%d: %v", starts.Load(), clipRequests.Load(), err)
			}
			if tc.response != 0 || tc.inputDenied || tc.timeout {
				if errors.Is(err, desktop.ErrPermissionRequired) == tc.methodTimeout || tc.timeout && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("consent failure lost its type: %v", err)
				}
				return
			}
			if err != nil || chosen.Node != 42 || mode != wantMode || s.clipboardGranted != tc.clipboardGranted {
				t.Fatalf("node=%d, cursor mode=%d, clipboard=%v: %v", chosen.Node, mode, s.clipboardGranted, err)
			}
		})
	}
}
