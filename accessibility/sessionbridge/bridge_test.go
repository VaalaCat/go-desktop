package sessionbridge

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/accessibility"
	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

type scopedNative struct {
	called bool
	closed bool
	stale  bool
}

func (s *scopedNative) Capabilities() accessibility.Capabilities {
	return accessibility.Capabilities{Inspect: true, Actions: true}
}
func (s *scopedNative) Snapshot(context.Context) (accessibility.Tree, error) {
	now := time.Now()
	return accessibility.Tree{ObservedFrom: now.Add(-time.Millisecond), ObservedUntil: now, Coordinates: accessibility.UIAScreen, Root: "local-root", ExpiresAt: now.Add(time.Second), Elements: []accessibility.Element{{Ref: "local-root", Role: "application", State: accessibility.State{Visible: true, Showing: true, Enabled: true}, ChildCount: 1}, {Ref: "local-entry", Parent: "local-root", Role: "entry", Name: "fixture", State: accessibility.State{Visible: true, Showing: true, Enabled: true, Editable: true}, Bounds: &accessibility.Bounds{X: 20, Y: 30, Width: 100, Height: 24}, Actions: []accessibility.ActionDescriptor{{Kind: accessibility.SetText}}}}}, nil
}
func (s *scopedNative) Perform(_ context.Context, ref accessibility.ElementRef, a accessibility.Action) error {
	if s.stale {
		return accessibility.ErrStaleElement
	}
	if ref != "local-entry" || a.Kind != accessibility.SetText || a.Text != "go-desktop 无障碍" {
		return errors.New("unexpected native reference")
	}
	s.called = true
	return nil
}
func (s *scopedNative) Close() error { s.closed = true; return nil }
func TestBridgeRealSessionTransportAndProviderLifetime(t *testing.T) {
	n := &scopedNative{}
	endpoint, e := NewEndpoint(n, session.SemanticOptions{AllowInspection: true, AllowNames: true, AllowActions: []session.SemanticActionDescriptor{{Kind: session.SemanticSetText}}})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := frame.New(8, 8, 0)
	d, _ := memory.New(b)
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l, r := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- session.NewServer(d, session.ServerConfig{TrustedStream: true, Semantic: endpoint}).ServeConn(ctx, l)
	}()
	c, e := session.Connect(ctx, r, session.ClientConfig{TrustedStream: true, Requested: session.FeatureSemantic | session.FeatureSemanticActions})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	tr, e := c.SemanticSnapshot(ctx)
	if e != nil || tr.Coordinates != session.SemanticUIAScreen || len(tr.Nodes) != 2 || tr.Nodes[1].Ref == "local-entry" || tr.Nodes[1].Name != "fixture" {
		t.Fatal(tr, e)
	}
	if e = c.PerformSemantic(ctx, tr.Nodes[1].Ref, session.SemanticAction{Kind: session.SemanticSetText, Text: "go-desktop 无障碍"}); e != nil {
		t.Fatal(e)
	}
	if !n.called {
		t.Fatal("bridge did not forward native semantic text")
	}
	// Provider-native stale errors must remain typed but not expose raw details.
	tr, e = c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	n.stale = true
	if e = c.PerformSemantic(ctx, tr.Nodes[1].Ref, session.SemanticAction{Kind: session.SemanticSetText, Text: "go-desktop 无障碍"}); !errors.Is(e, session.ErrSemanticStale) {
		t.Fatal(e)
	}
	c.Close()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("server didn't stop")
	}
	if n.closed {
		t.Fatal("endpoint closed caller-owned provider")
	}
	n.Close()
}
