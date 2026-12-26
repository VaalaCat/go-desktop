package accessibility

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeAXNode struct {
	pid      int32
	parent   axObject
	element  Element
	children []axObject
}
type fakeAX struct {
	isTrusted bool
	id        axIdentity
	nodes     map[axObject]fakeAXNode
	retained  map[axObject]int
	readCount map[axObject]int
	acted     []Action
}

func newFakeAX() *fakeAX {
	return &fakeAX{isTrusted: true, id: axIdentity{123, 456}, retained: make(map[axObject]int), readCount: make(map[axObject]int), nodes: map[axObject]fakeAXNode{
		1: {pid: 42, element: Element{Role: "AXApplication"}, children: []axObject{2, 3, 4, 2, 1}},
		2: {pid: 42, parent: 1, element: Element{Role: "AXTextField", Name: "Field", Actions: []ActionDescriptor{{Kind: SetText}}}},
		3: {pid: 42, parent: 1, element: Element{Role: "AXTextField", Name: "SECRET", State: State{Protected: true}, Actions: []ActionDescriptor{{Kind: SetText}}}, children: []axObject{5}},
		4: {pid: 43, parent: 1, element: Element{Role: "AXTextField", Name: "foreign"}},
		5: {pid: 42, parent: 3, element: Element{Role: "AXTextField", Name: "SECRET CHILD"}},
	}}
}
func (f *fakeAX) trusted() bool                      { return f.isTrusted }
func (f *fakeAX) identity(int32) (axIdentity, error) { return f.id, nil }
func (f *fakeAX) root(int32) axObject                { f.retained[1]++; return 1 }
func (f *fakeAX) release(o axObject)                 { f.retained[o]-- }
func (f *fakeAX) equal(x, y axObject) bool           { return x == y }
func (f *fakeAX) pid(ctx context.Context, o axObject) (int32, error) {
	return f.nodes[o].pid, ctx.Err()
}
func (f *fakeAX) read(ctx context.Context, o axObject, actions bool) (Element, error) {
	f.readCount[o]++
	n := f.nodes[o]
	e := n.element
	e.ChildCount = len(n.children)
	if !actions {
		e.Actions = nil
	}
	return e, ctx.Err()
}
func (f *fakeAX) children(ctx context.Context, o axObject, max int) ([]axObject, error) {
	c := f.nodes[o].children
	if len(c) > max {
		c = c[:max]
	}
	for _, v := range c {
		f.retained[v]++
	}
	return c, ctx.Err()
}
func (f *fakeAX) parent(ctx context.Context, o axObject) (axObject, error) {
	p := f.nodes[o].parent
	if p != 0 {
		f.retained[p]++
	}
	return p, ctx.Err()
}
func (f *fakeAX) action(ctx context.Context, o axObject, a Action) error {
	f.acted = append(f.acted, a)
	return ctx.Err()
}
func (f *fakeAX) assertReleased(t *testing.T) {
	t.Helper()
	for o, n := range f.retained {
		if n != 0 {
			t.Errorf("object %d retained %d", o, n)
		}
	}
}
func openFakeAX(t *testing.T, f *fakeAX, writable bool, l Limits) Session {
	t.Helper()
	var e error
	l, e = l.normalize()
	if e != nil {
		t.Fatal(e)
	}
	s, e := newAXSession(context.Background(), AXOptions{Enable: true, PID: 42, AllowActions: writable, Limits: l}, f)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close(); f.assertReleased(t) })
	return s
}
func TestAXAuthorizationAndSnapshot(t *testing.T) {
	ctx := context.Background()
	if _, e := OpenAX(ctx, AXOptions{}); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	if _, e := OpenAX(ctx, AXOptions{Enable: true, PID: 42, Limits: Limits{MaxNodes: 2049}}); !errors.Is(e, ErrLimit) {
		t.Fatal(e)
	}
	f := newFakeAX()
	f.isTrusted = false
	l, _ := (Limits{}).normalize()
	if _, e := newAXSession(ctx, AXOptions{PID: 42, Limits: l}, f); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	f.isTrusted = true
	s := openFakeAX(t, f, true, l)
	tree, e := s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if len(tree.Elements) != 3 || !tree.Truncated || tree.Elements[2].Name != "" || len(tree.Elements[2].Actions) != 0 || f.readCount[4] != 0 || f.readCount[5] != 0 {
		t.Fatalf("snapshot %#v reads %v", tree, f.readCount)
	}
	ref := tree.Elements[1].Ref
	if e := s.Perform(ctx, ref, Action{Kind: SetText, Text: "中文🙂"}); e != nil {
		t.Fatal(e)
	}
	if len(f.acted) != 1 || f.acted[0].Text != "中文🙂" {
		t.Fatal(f.acted)
	}
	if e := s.Perform(ctx, tree.Elements[2].Ref, Action{Kind: SetText, Text: "secret"}); !errors.Is(e, ErrRejected) {
		t.Fatal(e)
	}
	if _, e := s.Snapshot(ctx); e != nil {
		t.Fatal(e)
	}
	if e := s.Perform(ctx, ref, Action{Kind: SetText, Text: "stale"}); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
}
func TestAXActionRevalidation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(*fakeAX)
		want   error
	}{
		{"foreign PID", func(f *fakeAX) { n := f.nodes[2]; n.pid = 43; f.nodes[2] = n }, ErrStaleElement},
		{"outside ancestry", func(f *fakeAX) { n := f.nodes[2]; n.parent = 4; f.nodes[2] = n }, ErrStaleElement},
		{"secure parent", func(f *fakeAX) { n := f.nodes[2]; n.parent = 3; f.nodes[2] = n }, ErrRejected},
		{"reused PID", func(f *fakeAX) { f.id.sec++ }, ErrStaleElement},
		{"permission revoked", func(f *fakeAX) { f.isTrusted = false }, ErrPermission},
		{"action withdrawn", func(f *fakeAX) { n := f.nodes[2]; n.element.Actions = nil; f.nodes[2] = n }, ErrRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAX()
			s := openFakeAX(t, f, true, Limits{})
			tree, e := s.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			tc.mutate(f)
			if e := s.Perform(ctx, tree.Elements[1].Ref, Action{Kind: SetText, Text: "test"}); !errors.Is(e, tc.want) {
				t.Fatal(e)
			}
			if len(f.acted) != 0 {
				t.Fatal(f.acted)
			}
		})
	}
}
func TestAXReadOnlyLimitsAndTTL(t *testing.T) {
	ctx := context.Background()
	f := newFakeAX()
	s := openFakeAX(t, f, false, Limits{MaxNodes: 2})
	tree, e := s.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if len(tree.Elements) != 2 || !tree.Truncated || len(tree.Elements[1].Actions) != 0 {
		t.Fatalf("%#v", tree)
	}
	if e = s.Perform(ctx, tree.Elements[1].Ref, Action{Kind: SetText, Text: "no"}); !errors.Is(e, ErrPermission) {
		t.Fatal(e)
	}
	f2 := newFakeAX()
	s2 := openFakeAX(t, f2, true, Limits{ReferenceTTL: time.Millisecond})
	tree, e = s2.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	time.Sleep(5 * time.Millisecond)
	if e = s2.Perform(ctx, tree.Elements[1].Ref, Action{Kind: SetText}); !errors.Is(e, ErrStaleElement) {
		t.Fatal(e)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = s2.Snapshot(cancelCtx); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
