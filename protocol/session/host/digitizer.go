package host

import (
	"context"

	"github.com/VaalaCat/go-desktop/desktop"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

// Digitizer obtains coordinate mapping for a previously rendered visual
// sequence. A pump-based UI that cannot block uses BeginExtension instead
// with operation "digitizer", Sequence as the actual rendered sequence.
func (s *Session) Digitizer(ctx context.Context, sequence uint64) (native.DigitizerInfo, error) {
	c, e := s.sessionClient()
	if e != nil {
		return native.DigitizerInfo{}, e
	}
	return c.Digitizer(ctx, sequence)
}
func (s *Session) SendTouch(f desktop.TouchFrame) error {
	if e := f.Validate(); e != nil {
		return e
	}
	f.Contacts = append([]desktop.TouchContact(nil), f.Contacts...)
	return s.send(InputEvent{Event: desktop.Event{Kind: Touch}, TouchFrame: &f})
}
func (s *Session) SendPen(p desktop.PenEvent) error {
	if e := p.Validate(); e != nil {
		return e
	}
	return s.send(InputEvent{Event: desktop.Event{Kind: Pen}, PenEvent: &p})
}
