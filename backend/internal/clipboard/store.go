// Package clipboard provides a bounded and deduplicating clipboard mailbox.
package clipboard

import (
	"bytes"
	"context"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
)

type Store struct {
	mu    sync.Mutex
	ch    chan struct{}
	state desktop.ClipboardSnapshot
	err   error
}

func NewStore() *Store { return &Store{ch: make(chan struct{})} }
func (s *Store) Publish(c desktop.ClipboardContent) error {
	if err := c.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.state.Sequence != 0 && s.state.Content.Text == c.Text && bytes.Equal(s.state.Content.PNG, c.PNG) {
		return nil
	}
	s.state.Sequence++
	s.state.Content = c.Clone()
	close(s.ch)
	s.ch = make(chan struct{})
	return nil
}
func (s *Store) Snapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	if err := ctx.Err(); err != nil {
		return desktop.ClipboardSnapshot{}, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return desktop.ClipboardSnapshot{}, nil, s.err
	}
	out := s.state
	out.Content = out.Content.Clone()
	return out, s.ch, nil
}
func (s *Store) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		if err == nil {
			err = desktop.ErrUnsupportedClipboard
		}
		s.err = err
		close(s.ch)
	}
}
