package accessibility

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// AXOptions explicitly selects one macOS application's PID. Opening a session
// never prompts for Accessibility permission or enumerates other applications.
type AXOptions struct {
	Enable, AllowActions bool
	PID                  int
	Limits               Limits
}

func OpenAX(ctx context.Context, o AXOptions) (Session, error) {
	if !o.Enable || o.PID <= 0 || int64(o.PID) > 1<<31-1 {
		return nil, ErrPermission
	}
	l, e := o.Limits.normalize()
	if e != nil {
		return nil, e
	}
	o.Limits = l
	return openAX(ctx, o)
}

type axObject uintptr
type axIdentity struct{ sec, usec uint64 }

// All objects returned by native (root/children/parent) are owned references.
// read only inspects metadata; action writes are separate. Native calls receive
// the caller's deadline and must not run in abandoned background goroutines.
type axNative interface {
	trusted() bool
	identity(int32) (axIdentity, error)
	root(int32) axObject
	release(axObject)
	equal(axObject, axObject) bool
	pid(context.Context, axObject) (int32, error)
	read(context.Context, axObject, bool) (Element, error)
	children(context.Context, axObject, int) ([]axObject, error)
	parent(context.Context, axObject) (axObject, error)
	action(context.Context, axObject, Action) error
}

type axEntry struct {
	obj     axObject
	actions []ActionDescriptor
}
type axSession struct {
	native   axNative
	root     axObject
	pid      int32
	identity axIdentity
	limits   Limits
	writable bool
	gate     chan struct{}
	closed   bool
	refs     map[ElementRef]axEntry
	expiry   time.Time
}

func newAXSession(ctx context.Context, o AXOptions, n axNative) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, o.Limits.Timeout)
	defer cancel()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if !n.trusted() {
		return nil, ErrPermission
	}
	identity, e := n.identity(int32(o.PID))
	if e != nil {
		return nil, e
	}
	root := n.root(int32(o.PID))
	if root == 0 {
		return nil, ErrUnsupported
	}
	s := &axSession{native: n, root: root, pid: int32(o.PID), identity: identity, limits: o.Limits, writable: o.AllowActions, gate: make(chan struct{}, 1)}
	s.gate <- struct{}{}
	if e = s.valid(ctx, root); e != nil {
		n.release(root)
		return nil, e
	}
	node, e := n.read(ctx, root, false)
	if e != nil {
		n.release(root)
		return nil, e
	}
	if node.Role != "AXApplication" {
		n.release(root)
		return nil, ErrUnsupported
	}
	if e = s.scope(ctx); e != nil {
		n.release(root)
		return nil, e
	}
	return s, nil
}
func (s *axSession) Capabilities() Capabilities {
	return Capabilities{Inspect: true, Actions: s.writable}
}
func (s *axSession) lock(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.gate:
		if e := ctx.Err(); e != nil {
			s.unlock()
			return e
		}
		if s.closed {
			s.unlock()
			return ErrStaleElement
		}
		return nil
	}
}
func (s *axSession) unlock() { s.gate <- struct{}{} }
func (s *axSession) clear() {
	for _, v := range s.refs {
		if v.obj != s.root {
			s.native.release(v.obj)
		}
	}
	s.refs = nil
	s.expiry = time.Time{}
}
func (s *axSession) Close() error {
	<-s.gate
	defer s.unlock()
	if !s.closed {
		s.closed = true
		s.clear()
		s.native.release(s.root)
	}
	return nil
}
func (s *axSession) scope(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if !s.native.trusted() {
		return ErrPermission
	}
	id, e := s.native.identity(s.pid)
	if e != nil || id != s.identity {
		return ErrStaleElement
	}
	return nil
}
func (s *axSession) valid(ctx context.Context, obj axObject) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	p, e := s.native.pid(ctx, obj)
	if e != nil {
		return e
	}
	if p != s.pid {
		return ErrStaleElement
	}
	return nil
}
func (s *axSession) Snapshot(ctx context.Context) (Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	if e := s.lock(ctx); e != nil {
		return Tree{}, e
	}
	defer s.unlock()
	started := time.Now()
	s.clear()
	if e := s.scope(ctx); e != nil {
		return Tree{}, e
	}
	var nonce [16]byte
	if _, e := rand.Read(nonce[:]); e != nil {
		return Tree{}, e
	}
	prefix := hex.EncodeToString(nonce[:])
	type item struct {
		obj    axObject
		parent ElementRef
		depth  int
	}
	q := []item{{obj: s.root}}
	s.refs = make(map[ElementRef]axEntry)
	t := Tree{ObservedFrom: started, Coordinates: AXScreenPoints}
	success := false
	defer func() {
		for _, p := range q {
			if p.obj != s.root {
				s.native.release(p.obj)
			}
		}
		if !success {
			s.clear()
		}
	}()
	for len(q) > 0 {
		p := q[0]
		q = q[1:]
		if e := s.valid(ctx, p.obj); e != nil {
			if p.obj != s.root {
				s.native.release(p.obj)
				t.Truncated = true
				if ctx.Err() == nil {
					continue
				}
			}
			return Tree{}, e
		}
		// A malformed provider may repeat/cycle its elements. CFEqual is
		// needed because separately retained references may have distinct addresses.
		duplicate := false
		for _, v := range s.refs {
			if s.native.equal(v.obj, p.obj) {
				duplicate = true
				break
			}
		}
		if duplicate {
			if p.obj != s.root {
				s.native.release(p.obj)
			}
			t.Truncated = true
			continue
		}
		node, e := s.native.read(ctx, p.obj, s.writable)
		if e != nil {
			if p.obj != s.root {
				s.native.release(p.obj)
				t.Truncated = true
				if ctx.Err() == nil {
					continue
				}
			}
			return Tree{}, e
		}
		node.Ref = ElementRef(fmt.Sprintf("%s:%d", prefix, len(t.Elements)))
		node.Parent = p.parent
		if node.State.Protected {
			node.Name = ""
			node.Actions = nil
		}
		s.refs[node.Ref] = axEntry{obj: p.obj, actions: append([]ActionDescriptor(nil), node.Actions...)}
		if len(t.Elements) == 0 {
			t.Root = node.Ref
		}
		t.Elements = append(t.Elements, node)
		budget := s.limits.MaxNodes - len(t.Elements) - len(q)
		if node.ChildCount <= 0 {
			continue
		}
		// Do not expand secure elements (even if provider exposes descendants).
		if node.State.Protected || p.depth >= s.limits.MaxDepth || budget <= 0 {
			t.Truncated = true
			continue
		}
		if budget > node.ChildCount {
			budget = node.ChildCount
		}
		children, e := s.native.children(ctx, p.obj, budget)
		if e != nil {
			if ctx.Err() != nil {
				return Tree{}, ctx.Err()
			}
			t.Truncated = true
			continue
		}
		if len(children) < node.ChildCount {
			t.Truncated = true
		}
		for _, c := range children {
			if c == 0 {
				t.Truncated = true
				continue
			}
			// native result may retain the exact root pointer; release its extra ownership.
			if c == s.root {
				s.native.release(c)
				t.Truncated = true
				continue
			}
			q = append(q, item{c, node.Ref, p.depth + 1})
		}
	}
	if e := s.scope(ctx); e != nil {
		return Tree{}, e
	}
	t.ObservedUntil = time.Now()
	s.expiry = t.ObservedUntil.Add(s.limits.ReferenceTTL)
	t.ExpiresAt = s.expiry
	success = true
	return t, nil
}

func (s *axSession) Perform(ctx context.Context, ref ElementRef, a Action) error {
	if !s.writable {
		return ErrPermission
	}
	if len(a.Name) > 1024 || len(a.Text) > 65536 || !utf8.ValidString(a.Text) || (a.Kind != SetText && a.Text != "") || (a.Kind != Invoke && a.Name != "") {
		return ErrLimit
	}
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	if e := s.lock(ctx); e != nil {
		return e
	}
	defer s.unlock()
	if e := s.scope(ctx); e != nil {
		return e
	}
	v, ok := s.refs[ref]
	if !time.Now().Before(s.expiry) {
		s.clear()
		return ErrStaleElement
	}
	if !ok {
		return ErrStaleElement
	}
	advertised := false
	for _, d := range v.actions {
		if d.Kind == a.Kind && d.Name == a.Name {
			advertised = true
			break
		}
	}
	if !advertised {
		return ErrRejected
	}
	// Revalidate PID and ancestry, including protection of ancestors, before
	// each write. Never operate on an object reparented outside the scoped root.
	current := v.obj
	owned := false
	defer func() {
		if owned {
			s.native.release(current)
		}
	}()
	for depth := 0; ; depth++ {
		if e := s.valid(ctx, current); e != nil {
			return e
		}
		node, e := s.native.read(ctx, current, current == v.obj)
		if e != nil {
			return e
		}
		if node.State.Protected {
			return ErrRejected
		}
		if depth == 0 {
			allowed := false
			for _, d := range node.Actions {
				if d.Kind == a.Kind && d.Name == a.Name {
					allowed = true
					break
				}
			}
			if !allowed {
				return ErrRejected
			}
		}
		if s.native.equal(current, s.root) {
			break
		}
		if depth >= s.limits.MaxDepth {
			return ErrStaleElement
		}
		p, e := s.native.parent(ctx, current)
		if owned {
			s.native.release(current)
		}
		current = p
		owned = p != 0
		if e != nil || p == 0 {
			return ErrStaleElement
		}
	}
	if e := s.scope(ctx); e != nil {
		return e
	}
	if e := s.valid(ctx, v.obj); e != nil {
		return e
	}
	// Revalidate the leaf again after ancestry walk.
	node, e := s.native.read(ctx, v.obj, true)
	if e != nil {
		return e
	}
	if node.State.Protected {
		return ErrRejected
	}
	for _, d := range node.Actions {
		if d.Kind == a.Kind && d.Name == a.Name {
			if e := ctx.Err(); e != nil {
				return e
			}
			if e = s.scope(ctx); e != nil {
				return e
			}
			return s.native.action(ctx, v.obj, a)
		}
	}
	return ErrRejected
}

func axProtected(role, subrole string) bool {
	v := strings.ToLower(role + " " + subrole)
	return strings.Contains(v, "securetext") || strings.Contains(v, "password")
}

var errAXNoAttribute = errors.New("accessibility: native AX attribute not supplied")
