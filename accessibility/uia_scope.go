package accessibility

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// UIA operations are serialized by one worker. A successful native walk
// returns an owned reference; all release calls execute on that worker.
type uiaDriver interface {
	validateRoot() error
	root() uintptr
	pid(uintptr) (uint32, error)
	protected(uintptr) (bool, error)
	read(uintptr) (Element, error)
	first(uintptr) (uintptr, error)
	next(uintptr) (uintptr, error)
	parent(uintptr) (uintptr, error)
	equal(uintptr, uintptr) (bool, error)
	release(uintptr)
	perform(context.Context, uintptr, Action) error
	close()
}

type uiaEntry struct {
	native  uintptr
	element Element
	owned   bool
}

type uiaScope struct {
	d       uiaDriver
	o       UIAOptions
	refs    map[ElementRef]uiaEntry
	expires time.Time
}

func (s *uiaScope) clear() {
	for _, r := range s.refs {
		if r.owned {
			s.d.release(r.native)
		}
	}
	s.refs = nil
	s.expires = time.Time{}
}
func (s *uiaScope) close() { s.clear(); s.d.close() }

func uiaRef() (ElementRef, error) {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return ElementRef(hex.EncodeToString(nonce[:])), nil
}

func (s *uiaScope) snapshot(ctx context.Context) (Tree, error) {
	s.clear()
	tree := Tree{ObservedFrom: time.Now(), Coordinates: UIAScreen}
	if err := ctx.Err(); err != nil {
		return tree, err
	}
	if err := s.d.validateRoot(); err != nil {
		return tree, err
	}
	// The root is owned by the driver, not by the snapshot; its reference
	// remains valid for the whole driver lifetime.
	refs := make(map[ElementRef]uiaEntry)
	type queued struct {
		p      uintptr
		parent ElementRef
		depth  int
		owned  bool
	}
	queue := []queued{{p: s.d.root()}}
	discovered := 1
	success := false
	defer func() {
		if !success {
			for _, r := range refs {
				if r.owned {
					s.d.release(r.native)
				}
			}
		}
		for _, r := range queue {
			if r.owned {
				s.d.release(r.p)
			}
		}
	}()
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return Tree{}, err
		}
		q := queue[0]
		queue = queue[1:]
		// Reject foreign process boundary before reading metadata or following
		// descendants. A foreign child subtree is never traversed.
		pid, err := s.d.pid(q.p)
		if err != nil || pid != s.o.PID {
			if q.owned {
				s.d.release(q.p)
			}
			if !q.owned {
				return Tree{}, ErrStaleElement
			}
			tree.Truncated = true
			continue
		}
		if q.owned {
			if err := s.within(ctx, q.p, false); err != nil {
				s.d.release(q.p)
				tree.Truncated = true
				continue
			}
		}
		element, err := s.d.read(q.p)
		if err != nil {
			if q.owned {
				s.d.release(q.p)
			}
			return Tree{}, err
		}
		ref, err := uiaRef()
		if err != nil {
			if q.owned {
				s.d.release(q.p)
			}
			return Tree{}, err
		}
		element.Ref, element.Parent = ref, q.parent
		if !s.o.AllowActions {
			element.Actions = nil
		}
		if element.State.Protected {
			element.Name = ""
			element.Actions = nil
		}
		refs[ref] = uiaEntry{q.p, element, q.owned}
		if q.parent == "" {
			tree.Root = ref
		}
		// Child count is visible accepted/enumerated count, not an unbounded
		// exhaustive native query. Tree.Truncated distinguishes limits.
		if q.depth >= s.o.Limits.MaxDepth || discovered >= s.o.Limits.MaxNodes || element.State.Protected {
			tree.Truncated = true
		} else {
			child, err := s.d.first(q.p)
			if err != nil {
				return Tree{}, err
			}
			// Bound total enumeration including foreign siblings and cycles.
			for child != 0 {
				if err := ctx.Err(); err != nil {
					s.d.release(child)
					return Tree{}, err
				}
				if discovered >= s.o.Limits.MaxNodes {
					s.d.release(child)
					tree.Truncated = true
					break
				}
				// Queue owns this reference, even when its PID is foreign.
				queue = append(queue, queued{child, ref, q.depth + 1, true})
				discovered++
				element.ChildCount++
				next, err := s.d.next(child)
				if err != nil {
					return Tree{}, err
				}
				child = next
			}
		}
		stored := element
		stored.Actions = append([]ActionDescriptor(nil), element.Actions...)
		refs[ref] = uiaEntry{q.p, stored, q.owned}
		tree.Elements = append(tree.Elements, element)
	}
	if err := ctx.Err(); err != nil {
		return Tree{}, err
	}
	if err := s.d.validateRoot(); err != nil {
		return Tree{}, err
	}
	tree.ObservedUntil = time.Now()
	tree.ExpiresAt = tree.ObservedUntil.Add(s.o.Limits.ReferenceTTL)
	s.refs = refs
	s.expires = tree.ExpiresAt
	success = true
	return tree, nil
}

// Verify each current ancestor within the original application back to the
// selected root. No metadata is read outside the chosen subtree.
func (s *uiaScope) within(ctx context.Context, p uintptr, checkSelf bool) error {
	owned := false
	defer func() {
		if owned {
			s.d.release(p)
		}
	}()
	for depth := 0; depth <= s.o.Limits.MaxDepth; depth++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		pid, err := s.d.pid(p)
		if err != nil || pid != s.o.PID {
			return ErrStaleElement
		}
		if checkSelf || depth > 0 {
			protected, err := s.d.protected(p)
			if err != nil || protected {
				return ErrStaleElement
			}
		}
		eq, err := s.d.equal(p, s.d.root())
		if err != nil {
			return err
		}
		if eq {
			return nil
		}
		parent, err := s.d.parent(p)
		if err != nil {
			return err
		}
		if owned {
			s.d.release(p)
			owned = false
		}
		p = parent
		if p == 0 {
			return ErrStaleElement
		}
		owned = true
	}
	return ErrStaleElement
}

func (s *uiaScope) perform(ctx context.Context, ref ElementRef, action Action) error {
	if !s.o.AllowActions {
		return ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if time.Now().After(s.expires) {
		s.clear()
		return ErrStaleElement
	}
	entry, ok := s.refs[ref]
	if !ok {
		return ErrStaleElement
	}
	if action.Kind == SetText {
		if action.Name != "" || !utf8.ValidString(action.Text) || len(action.Text) > 65536 {
			return ErrLimit
		}
		for _, c := range action.Text {
			if c == 0 {
				return ErrRejected
			}
		}
	} else if action.Text != "" {
		return ErrRejected
	}
	advertised := func(e Element) bool {
		if e.State.Protected || !e.State.Enabled {
			return false
		}
		for _, a := range e.Actions {
			if a.Kind == action.Kind && a.Name == action.Name {
				return true
			}
		}
		return false
	}
	if !advertised(entry.element) {
		return ErrRejected
	}
	if err := s.d.validateRoot(); err != nil {
		return err
	}
	if err := s.within(ctx, entry.native, true); err != nil {
		return err
	}
	current, err := s.d.read(entry.native)
	if err != nil {
		return err
	}
	if !advertised(current) {
		return ErrRejected
	}
	if err := s.d.validateRoot(); err != nil {
		return err
	}
	if err := s.within(ctx, entry.native, true); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A provider can mutate after validation; there is no transactional
	// UIA tree+action operation. Native semantic methods are used directly.
	err = s.d.perform(ctx, entry.native, action)
	s.clear() // a requested mutation invalidates the previous snapshot.
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRejected, err)
	}
	return nil
}

var errUIAClosed = errors.New("accessibility: UIA session closed")
