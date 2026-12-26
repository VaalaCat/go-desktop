//go:build linux

package accessibility

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	accessible = "org.a11y.atspi.Accessible"
	component  = "org.a11y.atspi.Component"
	action     = "org.a11y.atspi.Action"
	editable   = "org.a11y.atspi.EditableText"
	props      = "org.freedesktop.DBus.Properties.Get"
	nullPath   = "/org/a11y/atspi/null"
	maxString  = 16384
	maxActions = 32
	maxText    = 65536
)

type nativeRef struct {
	Bus  string
	Path dbus.ObjectPath
}
type nodeInfo struct {
	ref                nativeRef
	element            Element
	nativeActions      map[string]int32
	managesDescendants bool
}
type atspiSession struct {
	conn     *dbus.Conn
	socket   net.Conn
	root     nativeRef
	limits   Limits
	writable bool
	gate     chan struct{}
	// gate guards below. Close cancels calls by closing conn.
	refs    map[ElementRef]nodeInfo
	expires time.Time
}

// Local only: reject tcp, autolaunch, multiple addresses, and non-Unix transports.
func unixAddress(address string) (string, error) {
	if !strings.HasPrefix(address, "unix:") || strings.Contains(address, ";") {
		return "", ErrUnsupported
	}
	var path string
	for _, field := range strings.Split(strings.TrimPrefix(address, "unix:"), ",") {
		k, v, ok := strings.Cut(field, "=")
		if !ok {
			return "", ErrUnsupported
		}
		switch k {
		case "path", "abstract":
			if path != "" {
				return "", ErrUnsupported
			}
			p, e := url.PathUnescape(v)
			if e != nil || p == "" || strings.ContainsRune(p, 0) {
				return "", ErrUnsupported
			}
			if k == "path" {
				if !strings.HasPrefix(p, "/") {
					return "", ErrUnsupported
				}
				path = p
			} else {
				path = "@" + p
			}
		case "guid": // metadata
		default:
			return "", ErrUnsupported
		}
	}
	if path == "" {
		return "", ErrUnsupported
	}
	return path, nil
}

func connectLocal(ctx context.Context, address string) (*dbus.Conn, net.Conn, error) {
	path, e := unixAddress(address)
	if e != nil {
		return nil, nil, e
	}
	raw, e := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if e != nil {
		return nil, nil, e
	}
	sock := raw.(*net.UnixConn)
	deadline, _ := ctx.Deadline()
	_ = sock.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = sock.Close() })
	conn, e := dbus.ConnectUnix(sock)
	if !stop() || ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		_ = sock.Close()
		return nil, nil, ctx.Err()
	}
	if e != nil {
		_ = sock.Close()
		return nil, nil, e
	}
	if e = sock.SetDeadline(time.Time{}); e != nil {
		_ = conn.Close()
		return nil, nil, e
	}
	return conn, sock, nil
}

func openATSPI(ctx context.Context, o ATSPIOptions) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, o.Limits.Timeout)
	defer cancel()
	path := dbus.ObjectPath(o.ObjectPath)
	if o.BusName == "" || o.BusName == "org.a11y.atspi.Registry" || !path.IsValid() || path == nullPath || path == "/" {
		return nil, fmt.Errorf("%w: explicit application bus and object path required", ErrPermission)
	}
	address := o.AccessibilityBusAddress
	if address == "" {
		session, socket, e := connectLocal(ctx, o.SessionBusAddress)
		if e != nil {
			return nil, e
		}
		stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
		e = session.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address)
		stop()
		_ = socket.Close()
		_ = session.Close()
		if e != nil {
			return nil, e
		}
	}
	conn, socket, e := connectLocal(ctx, address)
	if e != nil {
		return nil, e
	}
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	defer stop()
	fail := func(err error) (Session, error) { _ = socket.Close(); _ = conn.Close(); return nil, err }
	var owner string
	if e = conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, o.BusName).Store(&owner); e != nil {
		return fail(e)
	}
	var registryOwner string
	_ = conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, "org.a11y.atspi.Registry").Store(&registryOwner)
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	if owner == registryOwner || !strings.HasPrefix(owner, ":") {
		return fail(ErrPermission)
	}
	s := &atspiSession{conn: conn, socket: socket, root: nativeRef{owner, path}, limits: o.Limits, writable: o.AllowActions, gate: make(chan struct{}, 1)}
	s.gate <- struct{}{}
	// Validate the exact scoped endpoint, not the registry or unrelated apps.
	if _, e = s.readNode(ctx, s.root, false); e != nil {
		return fail(e)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return s, nil
}

func (s *atspiSession) Capabilities() Capabilities {
	return Capabilities{Inspect: true, Actions: s.writable}
}
func (s *atspiSession) Close() error {
	if s.socket != nil {
		_ = s.socket.Close()
	}
	return s.conn.Close()
}
func (s *atspiSession) lock(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.conn.Context().Done():
		return ErrStaleElement
	case <-s.gate:
		if ctx.Err() != nil || s.conn.Context().Err() != nil {
			s.unlock()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrStaleElement
		}
		return nil
	}
}
func (s *atspiSession) unlock() { s.gate <- struct{}{} }

func (s *atspiSession) call(ctx context.Context, r nativeRef, method string, args ...any) *dbus.Call {
	return s.conn.Object(r.Bus, r.Path).CallWithContext(ctx, method, 0, args...)
}
func property[T any](s *atspiSession, ctx context.Context, r nativeRef, iface, key string) (T, error) {
	var v dbus.Variant
	var zero T
	if e := s.call(ctx, r, props, iface, key).Store(&v); e != nil {
		return zero, e
	}
	var result T
	if e := dbus.Store([]any{v.Value()}, &result); e != nil {
		return zero, fmt.Errorf("accessibility: invalid property %s: %w", key, e)
	}
	return result, nil
}
func boundedString(v string) string {
	if len(v) <= maxString {
		return v
	}
	v = v[:maxString]
	for !utf8.ValidString(v) && len(v) > 0 {
		v = v[:len(v)-1]
	}
	return v
}
func hasState(states []uint32, code uint) bool {
	i := code / 32
	return int(i) < len(states) && states[i]&(1<<(code%32)) != 0
}
func (s *atspiSession) readNode(ctx context.Context, r nativeRef, metadata bool) (nodeInfo, error) {
	n := nodeInfo{ref: r}
	// Never load text/value, descriptions, selected text, or document contents.
	var e error
	if e = s.call(ctx, r, accessible+".GetRoleName").Store(&n.element.Role); e != nil {
		return n, e
	}
	n.element.Role = boundedString(n.element.Role)
	var states []uint32
	if e = s.call(ctx, r, accessible+".GetState").Store(&states); e != nil {
		return n, e
	}
	if len(states) != 2 || hasState(states, 6) || hasState(states, 27) {
		return n, ErrStaleElement
	} // DEFUNCT
	n.element.State = State{Visible: hasState(states, 30), Showing: hasState(states, 25), Enabled: hasState(states, 8) && hasState(states, 24), Focusable: hasState(states, 11), Focused: hasState(states, 12), Editable: hasState(states, 7), Protected: strings.Contains(strings.ToLower(n.element.Role), "password")}
	if !n.element.State.Protected {
		name, err := property[string](s, ctx, r, accessible, "Name")
		if err != nil {
			return n, err
		}
		if len(name) > maxString {
			return n, ErrLimit
		}
		n.element.Name = name
	}
	n.managesDescendants = hasState(states, 31)
	canAct := s.writable && n.element.State.Enabled && n.element.State.Showing && n.element.State.Visible
	count, e := property[int32](s, ctx, r, accessible, "ChildCount")
	if e != nil {
		return n, e
	}
	if count < 0 {
		return n, ErrStaleElement
	}
	n.element.ChildCount = int(count)
	if !metadata {
		return n, nil
	}
	var ifaces []string
	if e = s.call(ctx, r, accessible+".GetInterfaces").Store(&ifaces); e != nil {
		return n, e
	}
	for _, iface := range ifaces {
		switch iface {
		case component:
			var b Bounds
			if n.element.State.Visible && n.element.State.Showing {
				if s.call(ctx, r, component+".GetExtents", uint32(0)).Store(&b) == nil && b.Width > 0 && b.Height > 0 {
					n.element.Bounds = &b
				}
			}
			if canAct && n.element.State.Focusable {
				n.element.Actions = append(n.element.Actions, ActionDescriptor{Kind: Focus})
			}
		case action:
			if !canAct || n.element.State.Protected {
				continue
			}
			cnt, err := property[int32](s, ctx, r, action, "NActions")
			if err != nil {
				return n, err
			}
			if cnt < 0 || cnt > maxActions {
				return n, ErrLimit
			}
			n.nativeActions = make(map[string]int32, cnt)
			for i := int32(0); i < cnt; i++ {
				var a string
				if e = s.call(ctx, r, action+".GetName", i).Store(&a); e != nil {
					return n, e
				}
				if a == "" || len(a) > 256 {
					continue
				}
				if _, duplicate := n.nativeActions[a]; duplicate {
					return n, ErrUnsupported
				}
				n.nativeActions[a] = i
				n.element.Actions = append(n.element.Actions, ActionDescriptor{Kind: Invoke, Name: a})
			}
		case editable:
			if canAct && n.element.State.Editable && !n.element.State.Protected && !hasState(states, 43) {
				n.element.Actions = append(n.element.Actions, ActionDescriptor{Kind: SetText})
			}
		}
	}
	return n, nil
}

func makeRef() (ElementRef, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return ElementRef(hex.EncodeToString(b[:])), nil
}
func (s *atspiSession) Snapshot(ctx context.Context) (Tree, error) {
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	if e := s.lock(ctx); e != nil {
		return Tree{}, e
	}
	defer s.unlock()
	started := time.Now()
	// A synchronous D-Bus socket write may not honor CallWithContext.
	// Close the private connection on cancellation rather than retry a possibly
	// partially written request. A fresh session is required after timeout.
	if s.socket != nil {
		stop := context.AfterFunc(ctx, func() { _ = s.socket.Close() })
		defer stop()
	}
	s.refs = nil
	s.expires = time.Time{}
	root, e := makeRef()
	if e != nil {
		return Tree{}, e
	}
	type work struct {
		r          nativeRef
		id, parent ElementRef
		depth      int
	}
	queue := []work{{r: s.root, id: root}}
	refs := make(map[ElementRef]nodeInfo)
	visited := map[nativeRef]bool{s.root: true}
	tree := Tree{Root: root, ObservedFrom: started, Coordinates: ATSPIScreen}
	for i := 0; i < len(queue); i++ {
		w := queue[i]
		node, e := s.readNode(ctx, w.r, true)
		if e != nil {
			return Tree{}, e
		}
		node.element.Ref = w.id
		node.element.Parent = w.parent
		refs[w.id] = node
		element := node.element
		element.Actions = append([]ActionDescriptor(nil), element.Actions...)
		if element.Bounds != nil {
			b := *element.Bounds
			element.Bounds = &b
		}
		tree.Elements = append(tree.Elements, element)
		if w.depth >= s.limits.MaxDepth || node.managesDescendants {
			if node.element.ChildCount > 0 {
				tree.Truncated = true
			}
			continue
		}
		for j := 0; j < node.element.ChildCount; j++ {
			if len(queue) >= s.limits.MaxNodes {
				tree.Truncated = true
				break
			}
			var r nativeRef
			if e = s.call(ctx, w.r, accessible+".GetChildAtIndex", int32(j)).Store(&r); e != nil {
				return Tree{}, e
			}
			// Reject cross-application references and cyclic trees, and bound failed
			// child queries too. Parent and child paths do not share a prefix in AT-SPI.
			if r.Bus != s.root.Bus || !r.Path.IsValid() || r.Path == nullPath || visited[r] {
				tree.Truncated = true
				break
			}
			parent, err := property[nativeRef](s, ctx, r, accessible, "Parent")
			if err != nil {
				return Tree{}, err
			}
			if parent != w.r {
				tree.Truncated = true
				break
			}
			visited[r] = true
			id, e := makeRef()
			if e != nil {
				return Tree{}, e
			}
			queue = append(queue, work{r: r, id: id, parent: w.id, depth: w.depth + 1})
		}
	}
	if err := ctx.Err(); err != nil {
		return Tree{}, err
	}
	s.refs = refs
	tree.ObservedUntil = time.Now()
	s.expires = tree.ObservedUntil.Add(s.limits.ReferenceTTL)
	tree.ExpiresAt = s.expires
	return tree, nil
}

func (s *atspiSession) Perform(ctx context.Context, ref ElementRef, a Action) error {
	if !s.writable {
		return ErrPermission
	}
	if (a.Kind != SetText && a.Text != "") || (a.Kind != Invoke && a.Name != "") || len(a.Text) > maxText || !utf8.ValidString(a.Text) || strings.ContainsRune(a.Text, 0) {
		return ErrLimit
	}
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	defer cancel()
	if e := s.lock(ctx); e != nil {
		return e
	}
	defer s.unlock()
	// A synchronous D-Bus socket write may not honor CallWithContext.
	// Close the private connection on cancellation rather than retry a possibly
	// partially written request. A fresh session is required after timeout.
	if s.socket != nil {
		stop := context.AfterFunc(ctx, func() { _ = s.socket.Close() })
		defer stop()
	}
	old, ok := s.refs[ref]
	if !ok || !time.Now().Before(s.expires) {
		return ErrStaleElement
	}
	descriptor := ActionDescriptor{Kind: a.Kind, Name: a.Name}
	has := func(n nodeInfo) bool {
		for _, d := range n.element.Actions {
			if d == descriptor {
				return true
			}
		}
		return false
	}
	if !has(old) {
		return ErrUnsupported
	}
	// Verify that the element still belongs to the same selected root.
	for node := old; node.element.Parent != ""; {
		expected := s.refs[node.element.Parent]
		parent, e := property[nativeRef](s, ctx, node.ref, accessible, "Parent")
		if e != nil || parent != expected.ref {
			return ErrStaleElement
		}
		node = expected
	}
	// Revalidate the object and action just before invoking. Native toolkits may
	// reuse identical paths, and cannot offer atomic snapshot/action semantics.
	fresh, e := s.readNode(ctx, old.ref, true)
	if e != nil {
		return fmt.Errorf("%w: %v", ErrStaleElement, e)
	}
	if fresh.element.Role != old.element.Role || fresh.element.Name != old.element.Name || !has(fresh) || !time.Now().Before(s.expires) {
		return ErrStaleElement
	}
	// Invalidate the whole snapshot before any mutation; no automatic retry.
	s.refs = nil
	s.expires = time.Time{}
	var accepted bool
	switch a.Kind {
	case Invoke:
		e = s.call(ctx, old.ref, action+".DoAction", fresh.nativeActions[a.Name]).Store(&accepted)
	case Focus:
		e = s.call(ctx, old.ref, component+".GrabFocus").Store(&accepted)
	case SetText:
		e = s.call(ctx, old.ref, editable+".SetTextContents", a.Text).Store(&accepted)
	default:
		return ErrUnsupported
	}
	if e != nil {
		return e
	}
	if !accepted {
		return ErrRejected
	}
	return nil
}
