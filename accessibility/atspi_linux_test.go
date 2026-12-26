//go:build linux

package accessibility

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fixture struct {
	mutation atomic.Int64
	text     atomic.Value
	foreign  atomic.Bool
	moved    atomic.Bool
	delay    atomic.Bool
}

func (f *fixture) reply(m *dbus.Message) ([]any, error) {
	method := m.Headers[dbus.FieldInterface].Value().(string) + "." + m.Headers[dbus.FieldMember].Value().(string)
	path := m.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)
	root := path == "/fixture/root"
	if m.Headers[dbus.FieldDestination].Value() != ":1.7" {
		return nil, fmt.Errorf("unscoped request")
	}
	switch method {
	case props:
		key := m.Body[1].(string)
		var val any
		switch key {
		case "Name":
			if f.delay.Load() {
				time.Sleep(150 * time.Millisecond)
			}
			if root {
				val = "Fixture app"
			} else {
				val = "Apply"
			}
		case "Parent":
			parent := dbus.ObjectPath("/fixture/root")
			if f.moved.Load() {
				parent = "/fixture/other"
			}
			val = nativeRef{":1.7", parent}
		case "ChildCount":
			if root {
				val = int32(1)
			} else {
				val = int32(0)
			}
		case "NActions":
			val = int32(1)
		default:
			return nil, fmt.Errorf("unexpected property %s", key)
		}
		return []any{dbus.MakeVariant(val)}, nil
	case accessible + ".GetRoleName":
		if root {
			return []any{"application"}, nil
		}
		return []any{"push button"}, nil
	case accessible + ".GetState":
		return []any{[]uint32{(1 << 7) | (1 << 8) | (1 << 11) | (1 << 24) | (1 << 25) | (1 << 30), 0}}, nil
	case accessible + ".GetInterfaces":
		if root {
			return []any{[]string{accessible}}, nil
		}
		return []any{[]string{accessible, component, action, editable}}, nil
	case accessible + ".GetChildAtIndex":
		bus := ":1.7"
		if f.foreign.Load() {
			bus = ":1.8"
		}
		return []any{nativeRef{bus, "/fixture/child"}}, nil
	case component + ".GetExtents":
		return []any{Bounds{X: 10, Y: 20, Width: 30, Height: 40}}, nil
	case action + ".GetName":
		return []any{"click"}, nil
	case action + ".DoAction", component + ".GrabFocus":
		f.mutation.Add(1)
		return []any{true}, nil
	case editable + ".SetTextContents":
		f.text.Store(m.Body[0].(string))
		f.mutation.Add(1)
		return []any{true}, nil
	default:
		return nil, fmt.Errorf("unexpected method %s", method)
	}
}

func fixtureSession(t *testing.T, writable bool, limits Limits) (*atspiSession, *fixture) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	f := &fixture{}
	go func() {
		defer b.Close()
		reader := bufio.NewReader(b)
		if _, e := reader.ReadString('\n'); e != nil {
			return
		}
		if _, e := fmt.Fprint(b, "REJECTED EXTERNAL\r\n"); e != nil {
			return
		}
		if _, e := reader.ReadString('\n'); e != nil {
			return
		}
		if _, e := fmt.Fprint(b, "OK 12345678901234567890123456789012\r\n"); e != nil {
			return
		}
		if _, e := reader.ReadString('\n'); e != nil {
			return
		}
		for {
			m, e := dbus.DecodeMessage(reader)
			if e != nil {
				return
			}
			body, e := f.reply(m)
			response := &dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldReplySerial: dbus.MakeVariant(m.Serial()),
				dbus.FieldSender:      dbus.MakeVariant(":1.7"),
			}, Body: body}
			if e != nil {
				response.Type = dbus.TypeError
				response.Headers[dbus.FieldErrorName] = dbus.MakeVariant("org.fixture.Error")
				response.Body = []any{e.Error()}
			}
			response.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(response.Body...))
			if e = response.EncodeTo(b, binary.LittleEndian); e != nil {
				return
			}
		}
	}()
	c, e := dbus.NewConn(a)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	if e = c.Auth(nil); e != nil {
		t.Fatal(e)
	}
	_ = a.SetDeadline(time.Time{})
	limits, e = limits.normalize()
	if e != nil {
		t.Fatal(e)
	}
	s := &atspiSession{conn: c, root: nativeRef{":1.7", "/fixture/root"}, limits: limits, writable: writable, gate: make(chan struct{}, 1)}
	s.gate <- struct{}{}
	return s, f
}
func TestWireScopedActions(t *testing.T) {
	s, f := fixtureSession(t, true, Limits{})
	ctx := context.Background()
	tree, e := s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if len(tree.Elements) != 2 || tree.Truncated {
		t.Fatalf("%+v", tree)
	}
	child := tree.Elements[1]
	if child.Bounds == nil || child.Bounds.Width != 30 || child.Parent != tree.Root || len(child.Actions) != 3 {
		t.Fatalf("%+v", child)
	}
	// Caller-mutated result must not mutate the session's action authorization.
	child.Actions[0] = ActionDescriptor{Kind: Invoke, Name: "evil"}
	if e = s.Perform(ctx, child.Ref, Action{Kind: Invoke, Name: "evil"}); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if e = s.Perform(ctx, child.Ref, Action{Kind: Invoke, Name: "click"}); e != nil {
		t.Fatal(e)
	}
	if f.mutation.Load() != 1 {
		t.Fatal("not invoked")
	}
	if e = s.Perform(ctx, child.Ref, Action{Kind: Invoke, Name: "click"}); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
	tree, e = s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	child = tree.Elements[1]
	if e = s.Perform(ctx, child.Ref, Action{Kind: SetText, Text: "测试🐈"}); e != nil || f.text.Load() != "测试🐈" {
		t.Fatal(e)
	}
	tree, e = s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	f.moved.Store(true)
	if e = s.Perform(ctx, tree.Elements[1].Ref, Action{Kind: Focus}); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
	if f.mutation.Load() != 2 {
		t.Fatal("moved element action")
	}
}
func TestWireLimitsAndPermission(t *testing.T) {
	s, f := fixtureSession(t, false, Limits{MaxNodes: 1})
	tree, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if !tree.Truncated || len(tree.Elements) != 1 || len(tree.Elements[0].Actions) != 0 {
		t.Fatal(tree)
	}
	if e = s.Perform(context.Background(), tree.Root, Action{Kind: Focus}); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	if f.mutation.Load() != 0 {
		t.Fatal("mutation")
	}
}
func TestWireForeignAndExpire(t *testing.T) {
	s, f := fixtureSession(t, true, Limits{ReferenceTTL: 20 * time.Millisecond})
	f.foreign.Store(true)
	tree, e := s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if len(tree.Elements) != 1 || !tree.Truncated {
		t.Fatal(tree)
	}
	f.foreign.Store(false)
	tree, e = s.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	time.Sleep(30 * time.Millisecond)
	if e = s.Perform(context.Background(), tree.Elements[1].Ref, Action{Kind: Focus}); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
}
func TestWireCancellation(t *testing.T) {
	s, f := fixtureSession(t, true, Limits{})
	f.delay.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, e := s.Snapshot(ctx); e == nil || !strings.Contains(e.Error(), "deadline") {
		t.Fatal(e)
	}
}
func TestUnixAddress(t *testing.T) {
	for _, a := range []string{"autolaunch:", "tcp:host=localhost", "unix:path=relative", "unix:path=/tmp/foo;unix:path=/tmp/bar", "unix:path=/tmp/%00", "unix:path=/a,abstract=x"} {
		if _, e := unixAddress(a); e == nil {
			t.Fatal(a)
		}
	}
	if a, e := unixAddress("unix:abstract=foo%2cbar,guid=123"); e != nil || a != "@foo,bar" {
		t.Fatal(a, e)
	}
}
