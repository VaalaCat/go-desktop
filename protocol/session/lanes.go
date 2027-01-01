package session

import (
	"bytes"
	"crypto/rand"
	"io"
	"sync"
)

// Lanes optionally separates reliable picture replies from ordered control
// requests, replies and events. Both streams must be authenticated, authorized
// and associated with the same logical peer by the host. The picture stream is
// still reliable and ordered: exact deltas are never allowed to disappear.
// A nil Picture uses Control for everything (including SSH/stdin and WSS).
//
// ConnectLanes and ServeLanes take ownership of both streams, including on
// failure; the source/desktop remains owned by the caller. If the peer does
// not negotiate the second lane, the unused stream is closed and the session
// proceeds on Control. The streams must be distinct and Close must unblock
// Read and Write.
type Lanes struct {
	Control io.ReadWriteCloser
	Picture io.ReadWriteCloser
	// Preview optionally carries expiring independent raster fragments; it
	// never carries control, geometry or the authoritative exact baseline.
	Preview PreviewLane
}

// Each owned stream closes once, even when context, handshake timeout and
// either reader/writer report failure concurrently.
type ownedLanes struct {
	Lanes
	controlOnce, pictureOnce, previewOnce sync.Once
}

func (l *ownedLanes) closePicture() {
	l.pictureOnce.Do(func() {
		if l.Picture != nil {
			_ = l.Picture.Close()
		}
	})
}
func (l *ownedLanes) closePreview() {
	l.previewOnce.Do(func() {
		if l.Preview != nil {
			_ = l.Preview.Close()
		}
	})
}
func (l *ownedLanes) close() {
	l.controlOnce.Do(func() {
		if l.Control != nil {
			_ = l.Control.Close()
		}
	})
	l.closePicture()
	l.closePreview()
}

func isPictureRequest(k kind) bool {
	return k == getFrame || k == getVideo || k == getVisual
}

// Bind the second stream to the exact hello exchange. This rejects accidental
// cross-wiring of independently opened streams; it is not authentication.
// The caller already asserts both lanes are authenticated and authorized.
const laneNonceBytes = 16

func bindClientPicture(control, picture *stream) ([laneNonceBytes]byte, error) {
	var nonce [laneNonceBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nonce, err
	}
	if err := control.send(bindPicture, 0, nonce[:]); err != nil {
		return nonce, err
	}
	if picture == nil {
		return nonce, nil
	}
	if err := picture.send(bindPicture, 0, nonce[:]); err != nil {
		return nonce, err
	}
	m, err := picture.read(false)
	if err != nil {
		return nonce, err
	}
	if m.k != bindPicture || m.id != 0 || !bytes.Equal(m.body, nonce[:]) {
		return nonce, ErrProtocol
	}
	return nonce, nil
}

func bindServerPicture(control, picture *stream) ([laneNonceBytes]byte, error) {
	var nonce [laneNonceBytes]byte
	m, err := control.read(true)
	if err != nil {
		return nonce, err
	}
	if m.k != bindPicture || m.id != 0 || len(m.body) != laneNonceBytes {
		return nonce, ErrProtocol
	}
	copy(nonce[:], m.body)
	if picture == nil {
		return nonce, nil
	}
	p, err := picture.read(true)
	if err != nil {
		return nonce, err
	}
	if p.k != bindPicture || p.id != 0 || !bytes.Equal(p.body, m.body) {
		return nonce, ErrProtocol
	}
	return nonce, picture.send(bindPicture, 0, m.body)
}
