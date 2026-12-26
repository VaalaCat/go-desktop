package server

import (
	"github.com/VaalaCat/go-desktop/desktop"
	"sync"
)

type targetControl struct {
	m     sync.Mutex
	users int
}

// RDP's ordinary source controller protects the desktop-global input. Routed
// windows instead share a lock only with another connection to that exact
// incarnation. A TargetRouter also enforces leases across protocols.
func (s *Server) targetControl(ref desktop.TargetRef) (*sync.Mutex, func()) {
	s.targetMu.Lock()
	if s.targetControllers == nil {
		s.targetControllers = make(map[desktop.TargetRef]*targetControl)
	}
	t := s.targetControllers[ref]
	if t == nil {
		t = &targetControl{}
		s.targetControllers[ref] = t
	}
	t.users++
	s.targetMu.Unlock()
	return &t.m, func() {
		s.targetMu.Lock()
		defer s.targetMu.Unlock()
		t.users--
		if t.users == 0 {
			delete(s.targetControllers, ref)
		}
	}
}
