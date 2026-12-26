package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	MaxSemanticBytes   = MaxControlBytes
	maxSemanticNodes   = 2048
	maxSemanticDepth   = 64
	maxSemanticText    = 16 << 10
	maxSemanticName    = 1024
	maxSemanticActions = 32
)

var (
	ErrSemanticStale       = errors.New("session: stale semantic reference")
	ErrSemanticDenied      = errors.New("session: semantic operation denied")
	ErrSemanticUnavailable = errors.New("session: semantic provider unavailable")
)

// SemanticRef is an opaque reference. Local provider references never cross
// the transport: Endpoint replaces them with independent random peer tokens.
type SemanticRef string
type SemanticActionKind string

const (
	SemanticInvoke  SemanticActionKind = "invoke"
	SemanticFocus   SemanticActionKind = "focus"
	SemanticSetText SemanticActionKind = "set-text"
)

type SemanticActionDescriptor struct {
	Kind SemanticActionKind
	Name string
}
type SemanticAction struct {
	Kind       SemanticActionKind
	Name, Text string
}
type SemanticCoordinates string

const (
	SemanticATSPIScreen    SemanticCoordinates = "atspi-screen"
	SemanticAXScreenPoints SemanticCoordinates = "ax-screen-points"
	SemanticUIAScreen      SemanticCoordinates = "uia-screen"
)

type SemanticBounds struct{ X, Y, Width, Height int32 }
type SemanticState struct{ Visible, Showing, Enabled, Focusable, Focused, Editable, Protected bool }
type SemanticNode struct {
	Ref, Parent SemanticRef
	Role, Name  string
	State       SemanticState
	Bounds      *SemanticBounds
	Actions     []SemanticActionDescriptor
	ChildCount  int
}
type SemanticTree struct {
	ObservedFrom, ObservedUntil time.Time
	Coordinates                 SemanticCoordinates
	Root                        SemanticRef
	Nodes                       []SemanticNode
	Truncated                   bool
	ExpiresAt                   time.Time
}

// SemanticSource is a caller-scoped, native or other authorized provider. It
// must provide a bounded parent-before-child tree and honor cancellation.
// Its own references are short lived, and Perform must verify current native
// identity, protection and advertised action, not trust the remote snapshot.
// Endpoint does not own or close the provider, and never accesses OS UI itself.
type SemanticSource interface {
	Snapshot(context.Context) (SemanticTree, error)
	Perform(context.Context, SemanticRef, SemanticAction) error
}

// SemanticOptions grants exact independent rights for a single scoped
// provider. Inspection is explicit. Names are omitted unless opted in; even
// then protected nodes and their descendants never disclose names or actions.
// AllowActions is an exact kind/name allowlist; no wildcard. SetText is an
// explicit independent kind with empty Name. Defaults do not allow actions.
type SemanticOptions struct {
	AllowInspection, AllowNames      bool
	AllowActions                     []SemanticActionDescriptor
	MaxNodes, MaxDepth, MaxTextBytes int
	TTL, Timeout                     time.Duration
}
type semanticEntry struct {
	source  SemanticRef
	actions map[SemanticActionDescriptor]bool
}

// SemanticEndpoint is a single-active-peer authority. BindPeer reserves it
// before negotiation completes; ResetPeer releases the successfully bound
// peer after its workers stop. Tokens are additionally scoped to one snapshot.
type SemanticEndpoint struct {
	source  SemanticSource
	opts    SemanticOptions
	allow   map[SemanticActionDescriptor]bool
	mu      sync.Mutex
	bound   bool
	refs    map[SemanticRef]semanticEntry
	expires time.Time
}

func NewSemanticEndpoint(source SemanticSource, o SemanticOptions) (*SemanticEndpoint, error) {
	if source == nil || !o.AllowInspection {
		return nil, ErrSemanticDenied
	}
	if o.MaxNodes == 0 {
		o.MaxNodes = 256
	}
	if o.MaxDepth == 0 {
		o.MaxDepth = 12
	}
	if o.MaxTextBytes == 0 {
		o.MaxTextBytes = 4096
	}
	if o.TTL == 0 {
		o.TTL = 10 * time.Second
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Second
	}
	if o.MaxNodes < 1 || o.MaxNodes > maxSemanticNodes || o.MaxDepth < 1 || o.MaxDepth > maxSemanticDepth || o.MaxTextBytes < 1 || o.MaxTextBytes > maxSemanticText || o.TTL < time.Millisecond || o.TTL > time.Minute || o.Timeout < time.Millisecond || o.Timeout > 30*time.Second || len(o.AllowActions) > maxSemanticActions {
		return nil, ErrProtocol
	}
	e := &SemanticEndpoint{source: source, opts: o, allow: make(map[SemanticActionDescriptor]bool)}
	for _, a := range o.AllowActions {
		if !validSemanticDescriptor(a) {
			return nil, ErrProtocol
		}
		e.allow[a] = true
	}
	e.opts.AllowActions = nil // authorization is an immutable copied map
	return e, nil
}
func (e *SemanticEndpoint) Features() Features {
	if e == nil || e.source == nil || !e.opts.AllowInspection {
		return 0
	}
	f := FeatureSemantic
	if len(e.allow) > 0 {
		f |= FeatureSemanticActions
	}
	return f
}

// BindPeer reserves this endpoint for exactly one active peer. A second
// Server sharing the endpoint is denied rather than inheriting references.
// Only the successfully bound connection may ResetPeer after workers exit.
func (e *SemanticEndpoint) BindPeer() error {
	if e == nil || !e.Features().Has(FeatureSemantic) {
		return ErrSemanticUnavailable
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bound {
		return ErrSemanticUnavailable
	}
	e.bound = true
	e.clearLocked()
	return nil
}
func (e *SemanticEndpoint) ResetPeer() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clearLocked()
	e.bound = false
}
func (e *SemanticEndpoint) clearLocked() { e.refs = nil; e.expires = time.Time{} }

func validSemanticDescriptor(a SemanticActionDescriptor) bool {
	if !utf8.ValidString(a.Name) || len(a.Name) > 128 || strings.ContainsRune(a.Name, 0) {
		return false
	}
	switch a.Kind {
	case SemanticInvoke:
		return a.Name != ""
	case SemanticFocus, SemanticSetText:
		return a.Name == ""
	default:
		return false
	}
}
func validSemanticAction(a SemanticAction, maxText int) bool {
	return validSemanticDescriptor(SemanticActionDescriptor{a.Kind, a.Name}) && len(a.Text) <= maxText && utf8.ValidString(a.Text) && !strings.ContainsRune(a.Text, 0) && (a.Kind == SemanticSetText || a.Text == "")
}
func validSemanticRole(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ' ' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
func validSemanticCoordinates(c SemanticCoordinates) bool {
	return c == SemanticATSPIScreen || c == SemanticAXScreenPoints || c == SemanticUIAScreen
}
func validSemanticBounds(b *SemanticBounds) bool {
	if b == nil {
		return true
	}
	const maxCoord = 1 << 24
	return b.Width > 0 && b.Height > 0 && b.X >= -maxCoord && b.Y >= -maxCoord && int64(b.X)+int64(b.Width) <= maxCoord && int64(b.Y)+int64(b.Height) <= maxCoord && b.Width <= maxCoord && b.Height <= maxCoord
}
func validSemanticToken(ref SemanticRef) bool {
	if len(ref) != 32 {
		return false
	}
	var x [16]byte
	_, e := hex.Decode(x[:], []byte(ref))
	return e == nil
}
func issueSemanticToken() (SemanticRef, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", ErrSemanticUnavailable
	}
	return SemanticRef(hex.EncodeToString(b[:])), nil
}
func validSemanticTimes(t SemanticTree) bool {
	return !t.ObservedFrom.IsZero() && !t.ObservedUntil.IsZero() && !t.ExpiresAt.IsZero() && !t.ObservedUntil.Before(t.ObservedFrom) && !t.ExpiresAt.Before(t.ObservedUntil)
}
func safeSemanticError(e error) error {
	switch {
	case errors.Is(e, ErrSemanticStale):
		return ErrSemanticStale
	case errors.Is(e, ErrSemanticDenied), errors.Is(e, ErrUnsupported):
		return ErrSemanticDenied
	case errors.Is(e, context.Canceled):
		return context.Canceled
	case errors.Is(e, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return ErrSemanticUnavailable
	}
}

// Snapshot is not a live transactional UI view. It is bounded and scoped;
// old tokens are invalidated before invoking the provider, including failure.
func (e *SemanticEndpoint) snapshot(ctx context.Context, limit int) ([]byte, error) {
	if !e.Features().Has(FeatureSemantic) {
		return nil, ErrSemanticDenied
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.bound {
		return nil, ErrSemanticUnavailable
	}
	e.clearLocked()
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	t, err := e.source.Snapshot(ctx)
	if err != nil {
		return nil, safeSemanticError(err)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	if !validSemanticTimes(t) || !validSemanticCoordinates(t.Coordinates) || t.ObservedUntil.After(now) || !now.Before(t.ExpiresAt) || t.Root == "" || len(t.Nodes) == 0 || t.Nodes[0].Ref != t.Root || t.Nodes[0].Parent != "" {
		return nil, ErrSemanticUnavailable
	}
	out := SemanticTree{ObservedFrom: t.ObservedFrom, ObservedUntil: t.ObservedUntil, Coordinates: t.Coordinates, Nodes: make([]SemanticNode, 0, min(len(t.Nodes), e.opts.MaxNodes)), Truncated: t.Truncated, ExpiresAt: minTime(t.ExpiresAt, now.Add(e.opts.TTL))}
	root, err := issueSemanticToken()
	if err != nil {
		return nil, err
	}
	out.Root = root
	head, err := json.Marshal(out)
	if err != nil {
		return nil, ErrSemanticUnavailable
	}
	limit = min(limit, MaxSemanticBytes)
	used := len(head)
	type parentState struct {
		token             SemanticRef
		depth             int
		hidden, protected bool
	}
	parents := make(map[SemanticRef]parentState, min(len(t.Nodes), maxSemanticNodes))
	entries := make(map[SemanticRef]semanticEntry)
	tokens := map[SemanticRef]bool{root: true}
	textBudget := e.opts.MaxTextBytes
	for i, src := range t.Nodes[:min(len(t.Nodes), maxSemanticNodes)] {
		if i%32 == 0 {
			if err = ctx.Err(); err != nil {
				return nil, err
			}
		}
		if src.Ref == "" || len(src.Ref) > 256 {
			return nil, ErrSemanticUnavailable
		}
		if _, exists := parents[src.Ref]; exists {
			return nil, ErrSemanticUnavailable
		}
		var p parentState
		if i > 0 {
			var ok bool
			p, ok = parents[src.Parent]
			if !ok {
				return nil, ErrSemanticUnavailable
			}
		}
		depth := 0
		if i > 0 {
			depth = p.depth + 1
		}
		hidden := i > 0 && (p.hidden || p.protected) || depth > e.opts.MaxDepth
		if hidden {
			parents[src.Ref] = parentState{depth: depth, hidden: true}
			out.Truncated = true
			continue
		}
		if len(out.Nodes) >= e.opts.MaxNodes {
			out.Truncated = true
			break
		}
		tok := root
		if i > 0 {
			for {
				tok, err = issueSemanticToken()
				if err != nil {
					return nil, err
				}
				if !tokens[tok] {
					tokens[tok] = true
					break
				}
			}
		}
		node := SemanticNode{Ref: tok, Parent: p.token, Role: src.Role, State: src.State, ChildCount: min(max(src.ChildCount, 0), maxSemanticNodes)}
		if !validSemanticRole(node.Role) {
			node.Role = "unknown"
		}
		if validSemanticBounds(src.Bounds) && src.Bounds != nil {
			b := *src.Bounds
			node.Bounds = &b
		}
		if node.State.Protected {
			node.ChildCount = 0
			node.State.Editable = false
		}
		if e.opts.AllowNames && !node.State.Protected && utf8.ValidString(src.Name) && !strings.ContainsRune(src.Name, 0) {
			if len(src.Name) <= min(maxSemanticName, textBudget) {
				node.Name = src.Name
				textBudget -= len(src.Name)
			} else {
				out.Truncated = true
			}
		}
		allowed := make(map[SemanticActionDescriptor]bool)
		if !node.State.Protected && node.State.Enabled && node.State.Visible && node.State.Showing {
			for _, a := range src.Actions[:min(len(src.Actions), maxSemanticActions)] {
				if e.allow[a] && !allowed[a] && validSemanticDescriptor(a) && (a.Kind != SemanticSetText || node.State.Editable) {
					if len(a.Name) > textBudget {
						out.Truncated = true
						continue
					}
					textBudget -= len(a.Name)
					allowed[a] = true
					node.Actions = append(node.Actions, a)
				}
			}
		}
		body, err := json.Marshal(node)
		if err != nil {
			return nil, ErrSemanticUnavailable
		}
		if used+len(body)+1 > limit {
			out.Truncated = true
			break
		}
		used += len(body) + 1
		out.Nodes = append(out.Nodes, node)
		parents[src.Ref] = parentState{token: tok, depth: depth, protected: node.State.Protected}
		if len(allowed) > 0 {
			entries[tok] = semanticEntry{source: src.Ref, actions: allowed}
		}
	}
	if len(t.Nodes) > maxSemanticNodes {
		out.Truncated = true
	}
	if len(out.Nodes) == 0 {
		return nil, ErrSemanticUnavailable
	}
	body, err := json.Marshal(out)
	if err != nil || len(body) > limit {
		return nil, ErrSemanticUnavailable
	}
	if !time.Now().Before(out.ExpiresAt) {
		return nil, ErrSemanticStale
	}
	e.refs = entries
	e.expires = out.ExpiresAt
	return body, nil
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type semanticActionRequest struct {
	Ref    SemanticRef
	Action SemanticAction
}

func (e *SemanticEndpoint) perform(ctx context.Context, ref SemanticRef, a SemanticAction) error {
	if !e.Features().Has(FeatureSemanticActions) {
		return ErrSemanticDenied
	}
	if !validSemanticToken(ref) || !validSemanticAction(a, e.opts.MaxTextBytes) {
		return ErrSemanticDenied
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.bound {
		return ErrSemanticUnavailable
	}
	if !time.Now().Before(e.expires) {
		e.clearLocked()
		return ErrSemanticStale
	}
	entry, ok := e.refs[ref]
	if !ok {
		return ErrSemanticStale
	}
	if !entry.actions[SemanticActionDescriptor{a.Kind, a.Name}] {
		return ErrSemanticDenied
	}
	// An attempted authorized action can mutate the native tree. Invalidate
	// all references even if it fails; the peer must inspect again to retry.
	e.clearLocked()
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.source.Perform(ctx, entry.source, a); err != nil {
		return safeSemanticError(err)
	}
	return ctx.Err()
}

func (s *Server) semanticControl(ctx context.Context, n negotiation, m message) ([]byte, error) {
	endpoint := s.Config.Semantic
	switch m.k {
	case getSemantic:
		if endpoint == nil || !n.features.Has(FeatureSemantic) {
			return nil, ErrUnsupported
		}
		if len(m.body) != 0 {
			return nil, ErrProtocol
		}
		return endpoint.snapshot(ctx, n.limit)
	case performSemantic:
		if endpoint == nil || !n.features.Has(FeatureSemantic|FeatureSemanticActions) {
			return nil, ErrUnsupported
		}
		var q semanticActionRequest
		if parseJSON(m.body, &q) != nil {
			return nil, ErrProtocol
		}
		return nil, endpoint.perform(ctx, q.Ref, q.Action)
	default:
		return nil, ErrProtocol
	}
}

// SemanticSnapshot requests one bounded, sanitized native observation, with
// opaque connection/snapshot-scoped references and explicit coordinate space.
func (c *Client) SemanticSnapshot(ctx context.Context) (SemanticTree, error) {
	b, err := c.call(ctx, FeatureSemantic, getSemantic, nil)
	if err != nil {
		return SemanticTree{}, err
	}
	var t SemanticTree
	if len(b) > MaxSemanticBytes || json.Unmarshal(b, &t) != nil || !validRemoteSemanticTree(t) {
		c.finish(ErrProtocol)
		return SemanticTree{}, ErrProtocol
	}
	return t, nil
}
func validRemoteSemanticTree(t SemanticTree) bool {
	if !validSemanticTimes(t) || !validSemanticCoordinates(t.Coordinates) || !validSemanticToken(t.Root) || len(t.Nodes) == 0 || len(t.Nodes) > maxSemanticNodes || t.Nodes[0].Ref != t.Root || t.Nodes[0].Parent != "" {
		return false
	}
	type nodeDepth struct {
		depth     int
		protected bool
	}
	seen := make(map[SemanticRef]nodeDepth, len(t.Nodes))
	text := 0
	for i, n := range t.Nodes {
		if !validSemanticToken(n.Ref) || !validSemanticRole(n.Role) || !validSemanticBounds(n.Bounds) || len(n.Name) > maxSemanticName || !utf8.ValidString(n.Name) || strings.ContainsRune(n.Name, 0) || len(n.Actions) > maxSemanticActions || n.ChildCount < 0 || n.ChildCount > maxSemanticNodes {
			return false
		}
		if _, ok := seen[n.Ref]; ok {
			return false
		}
		depth := 0
		if i > 0 {
			p, ok := seen[n.Parent]
			if !ok || p.protected {
				return false
			}
			depth = p.depth + 1
			if depth > maxSemanticDepth {
				return false
			}
		}
		if n.State.Protected && (n.Name != "" || len(n.Actions) > 0 || n.ChildCount != 0 || n.State.Editable) {
			return false
		}
		if len(n.Actions) > 0 && (!n.State.Visible || !n.State.Showing || !n.State.Enabled) {
			return false
		}
		text += len(n.Name)
		for _, a := range n.Actions {
			if !validSemanticDescriptor(a) || a.Kind == SemanticSetText && !n.State.Editable {
				return false
			}
			text += len(a.Name)
		}
		if text > maxSemanticText {
			return false
		}
		seen[n.Ref] = nodeDepth{depth: depth, protected: n.State.Protected}
	}
	return true
}

// PerformSemantic requires an advertised action exactly matching the peer's
// allowlist. It does not fall back to synthetic input or clipboard typing.
func (c *Client) PerformSemantic(ctx context.Context, ref SemanticRef, a SemanticAction) error {
	if !c.Features().Has(FeatureSemantic | FeatureSemanticActions) {
		return ErrUnsupported
	}
	if !validSemanticToken(ref) || !validSemanticAction(a, maxSemanticText) {
		return ErrSemanticDenied
	}
	b, err := jsonBody(semanticActionRequest{ref, a})
	if err != nil {
		return err
	}
	out, err := c.call(ctx, FeatureSemanticActions, performSemantic, b)
	if err != nil {
		return err
	}
	if len(out) != 0 {
		return ErrProtocol
	}
	return nil
}

// SemanticRegionHint is geometry/non-text metadata only. It does not carry
// element names, tokens or any authority to act, nor prove a pixel change.
type SemanticRegionHint struct {
	Rect                         image.Rectangle
	Role                         string
	Focused, Editable, Protected bool
}

func (t SemanticTree) RegionHints(frameAt time.Time, maxSkew time.Duration, viewport image.Rectangle, project func(SemanticCoordinates, SemanticBounds) (image.Rectangle, bool)) ([]SemanticRegionHint, error) {
	if project == nil || viewport.Empty() || maxSkew <= 0 || maxSkew > 5*time.Second || len(t.Nodes) > maxSemanticNodes {
		return nil, ErrProtocol
	}
	if !validSemanticTimes(t) || !validSemanticCoordinates(t.Coordinates) || frameAt.IsZero() || frameAt.After(t.ExpiresAt) || frameAt.Before(t.ObservedUntil.Add(-maxSkew)) || frameAt.After(t.ObservedFrom.Add(maxSkew)) {
		return nil, ErrSemanticStale
	}
	out := make([]SemanticRegionHint, 0, min(len(t.Nodes), 128))
	for _, n := range t.Nodes {
		if !n.State.Visible || !n.State.Showing || n.Bounds == nil || !validSemanticBounds(n.Bounds) {
			continue
		}
		r, ok := project(t.Coordinates, *n.Bounds)
		if !ok {
			continue
		}
		r = r.Intersect(viewport)
		if !r.Empty() {
			out = append(out, SemanticRegionHint{r, n.Role, n.State.Focused, n.State.Editable, n.State.Protected})
		}
	}
	return out, nil
}
