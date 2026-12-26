package accessibility

import (
	"context"
	"errors"
	"testing"
	"time"
)

type uiaMockNode struct {
	pid      uint32
	parent   uintptr
	children []uintptr
	element  Element
}
type uiaMock struct {
	nodes     map[uintptr]*uiaMockNode
	held      map[uintptr]int
	readNodes map[uintptr]int
	actions   []Action
	valid     bool
	closed    bool
}

func newUIAMock() *uiaMock {
	normal := func(name string) Element {
		return Element{Name: name, State: State{Enabled: true, Focusable: true, Editable: true}, Actions: []ActionDescriptor{{Kind: Invoke, Name: "invoke"}, {Kind: Focus}, {Kind: SetText}}}
	}
	pw := normal("must redact")
	pw.State.Protected = true
	return &uiaMock{valid: true, nodes: map[uintptr]*uiaMockNode{
		1: {pid: 100, children: []uintptr{2, 3, 4}, element: normal("root")},
		2: {pid: 100, parent: 1, children: []uintptr{5}, element: normal("input")},
		3: {pid: 200, parent: 1, children: []uintptr{6}, element: normal("foreign")},
		4: {pid: 100, parent: 1, children: []uintptr{7}, element: pw},
		5: {pid: 100, parent: 2, element: normal("nested")},
		6: {pid: 200, parent: 3, element: normal("foreign child")},
		7: {pid: 100, parent: 4, element: normal("password child")},
		8: {pid: 100, element: normal("outside window")},
	}, held: map[uintptr]int{}, readNodes: map[uintptr]int{}}
}
func (m *uiaMock) validateRoot() error {
	if !m.valid {
		return ErrStaleElement
	}
	return nil
}
func (m *uiaMock) root() uintptr { return 1 }
func (m *uiaMock) pid(p uintptr) (uint32, error) {
	if n := m.nodes[p]; n != nil {
		return n.pid, nil
	}
	return 0, ErrStaleElement
}
func (m *uiaMock) protected(p uintptr) (bool, error) {
	if n := m.nodes[p]; n != nil {
		return n.element.State.Protected, nil
	}
	return false, ErrStaleElement
}
func (m *uiaMock) read(p uintptr) (Element, error) {
	m.readNodes[p]++
	e := m.nodes[p].element
	e.Actions = append([]ActionDescriptor(nil), e.Actions...)
	return e, nil
}
func (m *uiaMock) retain(p uintptr) uintptr {
	if p != 0 {
		m.held[p]++
	}
	return p
}
func (m *uiaMock) first(p uintptr) (uintptr, error) {
	n := m.nodes[p]
	if len(n.children) > 0 {
		return m.retain(n.children[0]), nil
	}
	return 0, nil
}
func (m *uiaMock) next(p uintptr) (uintptr, error) {
	n := m.nodes[p]
	parent := m.nodes[n.parent]
	if parent == nil {
		return 0, nil
	}
	for i, c := range parent.children {
		if c == p && i+1 < len(parent.children) {
			return m.retain(parent.children[i+1]), nil
		}
	}
	return 0, nil
}
func (m *uiaMock) parent(p uintptr) (uintptr, error) { return m.retain(m.nodes[p].parent), nil }
func (m *uiaMock) equal(a, b uintptr) (bool, error)  { return a == b, nil }
func (m *uiaMock) release(p uintptr)                 { m.held[p]-- }
func (m *uiaMock) perform(_ context.Context, p uintptr, a Action) error {
	m.actions = append(m.actions, a)
	return nil
}
func (m *uiaMock) close() { m.closed = true }
func (m *uiaMock) checkReleased(t *testing.T) {
	t.Helper()
	for p, n := range m.held {
		if n != 0 {
			t.Errorf("native ref %d leak/overrelease %d", p, n)
		}
	}
}

func mockScope(t *testing.T, m *uiaMock, write bool) *uiaScope {
	t.Helper()
	l, err := (Limits{MaxNodes: 20, MaxDepth: 5}).normalize()
	if err != nil {
		t.Fatal(err)
	}
	return &uiaScope{d: m, o: UIAOptions{PID: 100, HWND: 42, AllowActions: write, Limits: l}}
}
func findUIA(t *testing.T, tree Tree, name string) Element {
	t.Helper()
	for _, e := range tree.Elements {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("missing %s", name)
	return Element{}
}

func TestUIABoundedScopeAndProtectedMetadata(t *testing.T) {
	m := newUIAMock()
	s := mockScope(t, m, true)
	tree, err := s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Elements) != 4 || !tree.Truncated || tree.Root == "" {
		t.Fatalf("unexpected tree %+v", tree)
	}
	for _, p := range []uintptr{3, 6, 7, 8} {
		if m.readNodes[p] != 0 {
			t.Fatalf("read outside scope/protected subtree %d", p)
		}
	}
	for _, e := range tree.Elements {
		if e.State.Protected && (e.Name != "" || len(e.Actions) != 0) {
			t.Fatal("protected metadata or actions leaked")
		}
	}
	root := findUIA(t, tree, "root")
	input := findUIA(t, tree, "input")
	nested := findUIA(t, tree, "nested")
	if input.Parent != root.Ref || nested.Parent != input.Ref {
		t.Fatal("tree parent hierarchy wrong")
	}
	if _, err := s.snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.perform(context.Background(), input.Ref, Action{Kind: Focus}); !errors.Is(err, ErrStaleElement) {
		t.Fatalf("old ref accepted: %v", err)
	}
	s.close()
	m.checkReleased(t)
	if !m.closed {
		t.Fatal("driver never closed")
	}
}

func TestUIAActionRevalidatesScopeAndProtection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*uiaMock)
		want   error
	}{
		{"root replaced", func(m *uiaMock) { m.valid = false }, ErrStaleElement},
		{"moved outside HWND subtree", func(m *uiaMock) { m.nodes[2].parent = 8 }, ErrStaleElement},
		{"different process", func(m *uiaMock) { m.nodes[2].pid = 500 }, ErrStaleElement},
		{"now protected", func(m *uiaMock) { m.nodes[2].element.State.Protected = true }, ErrStaleElement},
		{"disabled", func(m *uiaMock) { m.nodes[2].element.State.Enabled = false }, ErrRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newUIAMock()
			s := mockScope(t, m, true)
			tree, err := s.snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ref := findUIA(t, tree, "input").Ref
			tc.mutate(m)
			if err := s.perform(context.Background(), ref, Action{Kind: Invoke, Name: "invoke"}); !errors.Is(err, tc.want) {
				t.Fatalf("want %v got %v", tc.want, err)
			}
			if len(m.actions) != 0 {
				t.Fatal("native mutation leaked")
			}
			s.close()
			m.checkReleased(t)
		})
	}
}

func TestUIAOptInAndOneSnapshotTokens(t *testing.T) {
	m := newUIAMock()
	s := mockScope(t, m, false)
	tree, err := s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ref := findUIA(t, tree, "input").Ref
	if err = s.perform(context.Background(), ref, Action{Kind: Focus}); !errors.Is(err, ErrPermission) {
		t.Fatal(err)
	}
	for _, e := range tree.Elements {
		if len(e.Actions) != 0 {
			t.Fatal("advertised writes without permission")
		}
	}
	s.close()
	m.checkReleased(t)
	m = newUIAMock()
	s = mockScope(t, m, true)
	tree, err = s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ref = findUIA(t, tree, "input").Ref
	if err = s.perform(context.Background(), ref, Action{Kind: SetText, Text: "测试"}); err != nil {
		t.Fatal(err)
	}
	if len(m.actions) != 1 {
		t.Fatal("semantic write not invoked")
	}
	if err = s.perform(context.Background(), ref, Action{Kind: Focus}); !errors.Is(err, ErrStaleElement) {
		t.Fatal("old token reusable", err)
	}
	tree, err = s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ref = findUIA(t, tree, "input").Ref
	s.expires = time.Now().Add(-time.Millisecond)
	if err = s.perform(context.Background(), ref, Action{Kind: Focus}); !errors.Is(err, ErrStaleElement) {
		t.Fatal("expired token reusable", err)
	}
	s.close()
	m.checkReleased(t)
}

func TestUIAHardTraversalBudget(t *testing.T) {
	m := newUIAMock()
	s := mockScope(t, m, true)
	s.o.Limits.MaxNodes = 2
	tree, err := s.snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Elements) != 2 || !tree.Truncated || m.readNodes[5] != 0 {
		t.Fatalf("limit not enforced %+v", tree)
	}
	s.close()
	m.checkReleased(t)
}
