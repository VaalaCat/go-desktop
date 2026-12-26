package cli

import (
	"bytes"
	"context"
	"sync"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
)

// Only for explicit synthetic fixture mode. This never reads/writes the
// user's OS clipboard; a copied content value is shared by consenting peers.
type syntheticClipboard struct {
	*memory.Desktop
	mu       sync.Mutex
	snapshot desktop.ClipboardSnapshot
	changed  chan struct{}
}

func newSyntheticClipboard(d *memory.Desktop) *syntheticClipboard {
	return &syntheticClipboard{Desktop: d, changed: make(chan struct{})}
}
func (s *syntheticClipboard) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return desktop.ClipboardSnapshot{}, nil, e
	}
	return desktop.ClipboardSnapshot{Sequence: s.snapshot.Sequence, Content: s.snapshot.Content.Clone()}, s.changed, nil
}
func (s *syntheticClipboard) SetClipboard(ctx context.Context, c desktop.ClipboardContent) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if e := c.Validate(); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot.Sequence > 0 && s.snapshot.Content.Text == c.Text && bytes.Equal(s.snapshot.Content.PNG, c.PNG) {
		return nil
	}
	s.snapshot.Sequence++
	s.snapshot.Content = c.Clone()
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}
