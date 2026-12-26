package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
)

var fixtureVisible = SemanticState{Visible: true, Showing: true, Enabled: true, Focusable: true}

func semanticBounds(x, y, w, h int32) *SemanticBounds { return &SemanticBounds{x, y, w, h} }

type semanticFixture struct {
	mu      sync.Mutex
	calls   int
	ref     SemanticRef
	action  SemanticAction
	fail    bool
	blocked chan struct{}
	extra   []SemanticNode
}

func (f *semanticFixture) Snapshot(ctx context.Context) (SemanticTree, error) {
	f.mu.Lock()
	fail, block, extra := f.fail, f.blocked, append([]SemanticNode(nil), f.extra...)
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return SemanticTree{}, ctx.Err()
		}
	}
	if fail {
		return SemanticTree{}, errors.New("private native object / SECRET-TEXT")
	}
	now := time.Now()
	protected := fixtureVisible
	protected.Protected = true
	protected.Editable = true
	editable := fixtureVisible
	editable.Editable = true
	editable.Focused = true
	return SemanticTree{ObservedFrom: now.Add(-time.Millisecond), ObservedUntil: now, ExpiresAt: now.Add(time.Minute), Coordinates: SemanticATSPIScreen, Root: "LOCAL-ROOT", Nodes: append([]SemanticNode{
		{Ref: "LOCAL-ROOT", Role: "application", Name: "Private app name", State: fixtureVisible, Bounds: semanticBounds(0, 0, 320, 180), ChildCount: 4},
		{Ref: "LOCAL-BUTTON", Parent: "LOCAL-ROOT", Role: "push button", Name: "Apply fixture", State: fixtureVisible, Bounds: semanticBounds(205, 132, 100, 32), Actions: []SemanticActionDescriptor{{SemanticInvoke, "press"}, {SemanticInvoke, "delete"}, {SemanticFocus, ""}}},
		{Ref: "LOCAL-PASSWORD", Parent: "LOCAL-ROOT", Role: "password text", Name: "SECRET-TEXT", State: protected, Bounds: semanticBounds(16, 85, 290, 30), ChildCount: 1, Actions: []SemanticActionDescriptor{{SemanticSetText, ""}}},
		{Ref: "LOCAL-SECRET-CHILD", Parent: "LOCAL-PASSWORD", Role: "text", Name: "SECRET-CHILD", State: fixtureVisible, Bounds: semanticBounds(20, 88, 10, 10), Actions: []SemanticActionDescriptor{{SemanticFocus, ""}}},
		{Ref: "LOCAL-ENTRY", Parent: "LOCAL-ROOT", Role: "entry", Name: "Input fixture", State: editable, Bounds: semanticBounds(16, 38, 290, 28), Actions: []SemanticActionDescriptor{{SemanticSetText, ""}}},
	}, extra...)}, nil
}
func (f *semanticFixture) Perform(ctx context.Context, ref SemanticRef, a SemanticAction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.ref = ref
	f.action = a
	if f.fail {
		return errors.New("native ref " + string(ref) + " SECRET-TEXT")
	}
	return nil
}
func (f *semanticFixture) count() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }
func semanticServer(t *testing.T, source SemanticSource, o SemanticOptions, limit int) *Server {
	t.Helper()
	e, err := NewSemanticEndpoint(source, o)
	if err != nil {
		t.Fatal(err)
	}
	buf, _ := frame.New(320, 180, 0)
	d, err := memory.New(buf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return NewServer(d, ServerConfig{TrustedStream: true, Semantic: e, MaxPayload: limit})
}
func semanticConnect(t *testing.T, s *Server, features Features) (*Client, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	left, right := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(ctx, fragmentedConn{left}) }()
	c, e := Connect(ctx, fragmentedConn{right}, ClientConfig{TrustedStream: true, Requested: features})
	if e != nil {
		cancel()
		t.Fatal(e)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			c.Close()
			cancel()
			left.Close()
			right.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("server leak")
			}
		})
	}
	t.Cleanup(stop)
	return c, stop
}
func semanticNode(t *testing.T, tr SemanticTree, role string) SemanticNode {
	t.Helper()
	for _, n := range tr.Nodes {
		if n.Role == role {
			return n
		}
	}
	t.Fatalf("missing role %q", role)
	return SemanticNode{}
}
func assertNoSemanticLeak(t *testing.T, tree SemanticTree, names bool) {
	t.Helper()
	raw, _ := json.Marshal(tree)
	str := string(raw)
	for _, bad := range []string{"LOCAL-", "SECRET-TEXT", "SECRET-CHILD"} {
		if strings.Contains(str, bad) {
			t.Fatalf("private data exposed: %s", bad)
		}
	}
	if !names && (strings.Contains(str, "Private app name") || strings.Contains(str, "Apply fixture") || strings.Contains(str, "Input fixture")) {
		t.Fatal("non-opt-in name exposed")
	}
}
func TestSemanticTrustedSessionScopedPrivacyAndActions(t *testing.T) {
	f := &semanticFixture{}
	s := semanticServer(t, f, SemanticOptions{AllowInspection: true, AllowActions: []SemanticActionDescriptor{{SemanticInvoke, "press"}, {SemanticSetText, ""}}}, 0)
	c, closePeer := semanticConnect(t, s, FeatureSemantic|FeatureSemanticActions|FeatureFrames)
	ctx := context.Background()
	if !c.Features().Has(FeatureSemantic | FeatureSemanticActions) {
		t.Fatal("feature missing")
	}
	tree, e := c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	assertNoSemanticLeak(t, tree, false)
	if len(tree.Nodes) != 4 || !tree.Truncated {
		t.Fatal("protected subtree was exposed or not marked truncated")
	}
	button := semanticNode(t, tree, "push button")
	secret := semanticNode(t, tree, "password text")
	entry := semanticNode(t, tree, "entry")
	if len(button.Actions) != 1 || button.Actions[0].Name != "press" || len(secret.Actions) != 0 || secret.Name != "" || secret.State.Editable || secret.ChildCount != 0 || len(entry.Actions) != 1 {
		t.Fatal("action/name rights incorrect")
	}
	if e = c.PerformSemantic(ctx, button.Ref, SemanticAction{Kind: SemanticInvoke, Name: "delete"}); !errors.Is(e, ErrSemanticDenied) {
		t.Fatalf("unapproved invoke: %v", e)
	}
	if e = c.PerformSemantic(ctx, secret.Ref, SemanticAction{Kind: SemanticSetText, Text: "denied"}); !errors.Is(e, ErrSemanticStale) {
		t.Fatalf("protected write: %v", e)
	}
	if f.count() != 0 {
		t.Fatal("denied actions reached provider")
	}
	if e = c.PerformSemantic(ctx, button.Ref, SemanticAction{Kind: SemanticInvoke, Name: "press"}); e != nil {
		t.Fatal(e)
	}
	if f.count() != 1 || f.ref != "LOCAL-BUTTON" || f.action.Name != "press" {
		t.Fatal("opaque token incorrectly routed")
	}
	if e = c.PerformSemantic(ctx, button.Ref, SemanticAction{Kind: SemanticInvoke, Name: "press"}); !errors.Is(e, ErrSemanticStale) {
		t.Fatalf("action replay allowed: %v", e)
	}
	tree, e = c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	entry = semanticNode(t, tree, "entry")
	if e = c.PerformSemantic(ctx, entry.Ref, SemanticAction{Kind: SemanticSetText, Text: "测试😀"}); e != nil {
		t.Fatal(e)
	}
	if f.count() != 2 || f.ref != "LOCAL-ENTRY" || f.action.Text != "测试😀" {
		t.Fatal("text not delivered exactly")
	}
	tree, e = c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	old := semanticNode(t, tree, "push button").Ref
	closePeer()
	c, _ = semanticConnect(t, s, FeatureSemantic|FeatureSemanticActions)
	if e = c.PerformSemantic(ctx, old, SemanticAction{Kind: SemanticInvoke, Name: "press"}); !errors.Is(e, ErrSemanticStale) {
		t.Fatalf("cross-peer stale: %v", e)
	}
	tree, e = c.SemanticSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	button = semanticNode(t, tree, "push button")
	if old == button.Ref {
		t.Fatal("token reused")
	}
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	if _, e = c.SemanticSnapshot(ctx); !errors.Is(e, ErrSemanticUnavailable) || strings.Contains(e.Error(), "SECRET") {
		t.Fatalf("provider error leaked: %v", e)
	}
	if e = c.PerformSemantic(ctx, button.Ref, SemanticAction{Kind: SemanticInvoke, Name: "press"}); !errors.Is(e, ErrSemanticStale) {
		t.Fatalf("failed snapshot did not revoke old refs: %v", e)
	}
}
func TestSemanticExplicitInspectionBoundsExpiryAndRegionHints(t *testing.T) {
	f := &semanticFixture{}
	if _, e := NewSemanticEndpoint(f, SemanticOptions{}); !errors.Is(e, ErrSemanticDenied) {
		t.Fatal("implicit inspection accepted")
	}
	if _, e := NewSemanticEndpoint(f, SemanticOptions{AllowInspection: true, AllowActions: []SemanticActionDescriptor{{SemanticInvoke, ""}}}); !errors.Is(e, ErrProtocol) {
		t.Fatal("wildcard actions accepted")
	}
	// Bound response by negotiated payload on actual wire; only a root/prefix
	// may fit, but root and all emitted parents remain valid.
	for i := 0; i < 50; i++ {
		f.extra = append(f.extra, SemanticNode{Ref: SemanticRef(strings.Repeat("x", i+1)), Parent: "LOCAL-ROOT", Role: "label", Name: strings.Repeat("name", 200), State: fixtureVisible})
	}
	s := semanticServer(t, f, SemanticOptions{AllowInspection: true, AllowNames: true, MaxNodes: 10, MaxTextBytes: 256}, 1024)
	c, _ := semanticConnect(t, s, FeatureFrames|FeatureSemantic|FeatureSemanticActions)
	if c.Features().Has(FeatureSemanticActions) {
		t.Fatal("actions advertised without allowlist")
	}
	tree, e := c.SemanticSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(tree)
	if len(raw) > 1024 || len(tree.Nodes) > 10 || !tree.Truncated {
		t.Fatalf("response limit violated %d bytes / %d nodes", len(raw), len(tree.Nodes))
	}
	assertNoSemanticLeak(t, tree, true)
	if e = c.PerformSemantic(context.Background(), tree.Root, SemanticAction{Kind: SemanticFocus}); !errors.Is(e, ErrUnsupported) {
		t.Fatalf("unnegotiated action: %v", e)
	}
	// A client that elects only frames never receives semantic rights.
	c2, _ := semanticConnect(t, semanticServer(t, &semanticFixture{}, SemanticOptions{AllowInspection: true}, 0), FeatureFrames)
	if _, e = c2.SemanticSnapshot(context.Background()); !errors.Is(e, ErrUnsupported) {
		t.Fatal("semantic inspection enabled without client request")
	}
	// Complete authorized named observation with bounded geometry and short TTL.
	q := &semanticFixture{}
	s2 := semanticServer(t, q, SemanticOptions{AllowInspection: true, AllowNames: true, TTL: 80 * time.Millisecond, AllowActions: []SemanticActionDescriptor{{SemanticInvoke, "press"}}}, 0)
	c3, _ := semanticConnect(t, s2, FeatureSemantic|FeatureSemanticActions)
	tr, e := c3.SemanticSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	assertNoSemanticLeak(t, tr, true)
	if semanticNode(t, tr, "push button").Name != "Apply fixture" {
		t.Fatal("opt-in name absent")
	}
	project := func(c SemanticCoordinates, b SemanticBounds) (image.Rectangle, bool) {
		if c != SemanticATSPIScreen {
			return image.Rectangle{}, false
		}
		return image.Rect(int(b.X), int(b.Y), int(b.X+b.Width), int(b.Y+b.Height)), true
	}
	hints, e := tr.RegionHints(tr.ObservedUntil, 100*time.Millisecond, image.Rect(0, 0, 320, 180), project)
	if e != nil || len(hints) != 4 {
		t.Fatal("region hints unavailable", e)
	}
	hb, _ := json.Marshal(hints)
	if bytes.Contains(hb, []byte("Apply fixture")) || bytes.Contains(hb, []byte(tr.Root)) {
		t.Fatal("non-text hint leaked token/name")
	}
	if _, e = tr.RegionHints(tr.ObservedUntil.Add(time.Second), 100*time.Millisecond, image.Rect(0, 0, 320, 180), project); !errors.Is(e, ErrSemanticStale) {
		t.Fatal("stale region mapping accepted")
	}
	// Write actual generated debug visualization of the received semantic tree,
	// not a native screenshot: role/state geometry over an owned fixture canvas.
	if path := os.Getenv("GO_DESKTOP_SEMANTIC_DEBUG_PNG"); path != "" {
		im := image.NewRGBA(image.Rect(0, 0, 320, 180))
		for y := 0; y < 180; y++ {
			for x := 0; x < 320; x++ {
				im.SetRGBA(x, y, color.RGBA{20, 30, 44, 255})
			}
		}
		for _, h := range hints {
			col := color.RGBA{78, 161, 220, 255}
			if h.Protected {
				col = color.RGBA{224, 102, 98, 255}
			} else if h.Focused {
				col = color.RGBA{84, 210, 145, 255}
			}
			r := h.Rect
			for x := r.Min.X; x < r.Max.X; x++ {
				im.SetRGBA(x, r.Min.Y, col)
				im.SetRGBA(x, r.Max.Y-1, col)
			}
			for y := r.Min.Y; y < r.Max.Y; y++ {
				im.SetRGBA(r.Min.X, y, col)
				im.SetRGBA(r.Max.X-1, y, col)
			}
		}
		file, e := os.Create(path)
		if e != nil {
			t.Fatal(e)
		}
		e = png.Encode(file, im)
		file.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if e = c3.PerformSemantic(context.Background(), semanticNode(t, tr, "push button").Ref, SemanticAction{Kind: SemanticInvoke, Name: "press"}); !errors.Is(e, ErrSemanticStale) {
		t.Fatalf("expired token accepted: %v", e)
	}
}
func TestSemanticDepthAndProviderSanitize(t *testing.T) {
	f := &semanticFixture{extra: []SemanticNode{{Ref: "LOCAL-L1", Parent: "LOCAL-ROOT", Role: "group", State: fixtureVisible}, {Ref: "LOCAL-L2", Parent: "LOCAL-L1", Role: "group", Name: "deep", State: fixtureVisible}, {Ref: "LOCAL-L3", Parent: "LOCAL-L2", Role: "label", Name: "deep2", State: fixtureVisible}}}
	e, err := NewSemanticEndpoint(f, SemanticOptions{AllowInspection: true, MaxDepth: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.BindPeer(); err != nil {
		t.Fatal(err)
	}
	defer e.ResetPeer()
	b, err := e.snapshot(context.Background(), MaxSemanticBytes)
	if err != nil {
		t.Fatal(err)
	}
	var tr SemanticTree
	if json.Unmarshal(b, &tr) != nil || !validRemoteSemanticTree(tr) || len(tr.Nodes) != 5 || !tr.Truncated {
		t.Fatal("depth filtering incorrect")
	}
	// A native traversal waiting on the host must not block the visual lane.
	f.blocked = make(chan struct{})
	s := semanticServer(t, f, SemanticOptions{AllowInspection: true, Timeout: time.Second}, 0)
	c, _ := semanticConnect(t, s, FeatureSemantic|FeatureFrames)
	done := make(chan error, 1)
	go func() { _, e := c.SemanticSnapshot(context.Background()); done <- e }()
	v, err := c.NextFrame(context.Background())
	if err != nil || v.Buffer == nil {
		t.Fatal("visual blocked by semantic traversal", err)
	}
	close(f.blocked)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSemanticEndpointCannotBeSharedByLivePeers(t *testing.T) {
	f := &semanticFixture{}
	s := semanticServer(t, f, SemanticOptions{AllowInspection: true, AllowActions: []SemanticActionDescriptor{{SemanticInvoke, "press"}}}, 0)
	c, _ := semanticConnect(t, s, FeatureSemantic|FeatureSemanticActions)
	tree, e := c.SemanticSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	token := semanticNode(t, tree, "push button").Ref
	second := NewServer(s.Source, s.Config)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	l, r := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- second.ServeConn(ctx, l) }()
	other, e := Connect(ctx, r, ClientConfig{TrustedStream: true, Requested: FeatureSemantic | FeatureSemanticActions})
	if other != nil {
		other.Close()
	}
	if e == nil {
		t.Fatal("second concurrent peer bound shared endpoint")
	}
	if e = <-done; !errors.Is(e, ErrSemanticUnavailable) {
		t.Fatalf("unexpected bind error %v", e)
	}
	if e = c.PerformSemantic(context.Background(), token, SemanticAction{Kind: SemanticInvoke, Name: "press"}); e != nil {
		t.Fatalf("denied peer reset first peer's authority: %v", e)
	}
	if f.count() != 1 {
		t.Fatal("wrong calls")
	}
}
