package session

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"unicode/utf8"

	"github.com/VaalaCat/go-desktop/desktop"
)

// DisplayControl can be satisfied by desktop/engine.Session. Enumeration is
// independent of explicit permission to switch existing displays or modes.
// Live resizing is a separate capability on the capture source.
type DisplayControl interface {
	ListDisplays(context.Context) ([]desktop.Display, error)
	DisplayModes(context.Context, string) ([]desktop.DisplayMode, error)
	SetDisplayMode(context.Context, string, string) error
	Switch(context.Context, desktop.Spec) error
}
type PhysicalKey struct {
	Usage desktop.KeyUsage
	Down  bool
}
type modeRequest struct{ DisplayID, ModeID string }
type remoteFailure struct{ Code, Message string }

func (e *remoteFailure) Error() string {
	return fmt.Sprintf("session: remote %s: %s", e.Code, e.Message)
}
func (e *remoteFailure) Is(target error) bool {
	switch e.Code {
	case "cursor-unavailable":
		return target == desktop.ErrCursorUnavailable
	case "file_unauthorized":
		return target == ErrFileUnauthorized
	case "file_stale":
		return target == ErrFileStale
	case "file_busy":
		return target == ErrFileBusy
	case "file_limit":
		return target == ErrFileLimit
	case "file_io":
		return target == ErrFileIO
	case "file_incomplete":
		return target == ErrFileIncomplete
	case "digitizer-stale":
		return target == desktop.ErrStaleInputGeometry
	case "digitizer-invalid":
		return target == desktop.ErrInvalidContact
	case "semantic-stale":
		return target == ErrSemanticStale
	case "semantic-denied":
		return target == ErrSemanticDenied
	case "semantic-unavailable":
		return target == ErrSemanticUnavailable
	default:
		return e.Code == "unsupported" && (target == ErrUnsupported || target == desktop.ErrUnsupportedInput || target == desktop.ErrUnsupportedClipboard || target == desktop.ErrUnsupportedDisplayMode || target == desktop.ErrUnsupportedTarget)
	}
}

// ErrorDetails is the structured diagnostic used by host APIs and HTTP.
type ErrorDetails struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// DescribeError preserves a remote failure code or classifies a local sentinel.
func DescribeError(e error) ErrorDetails {
	var remote *remoteFailure
	if errors.As(e, &remote) && remote.Code != "" {
		return ErrorDetails{remote.Code, remote.Message}
	}
	var coded interface{ ErrorCode() string }
	if errors.As(e, &coded) {
		return ErrorDetails{coded.ErrorCode(), e.Error()}
	}
	code := "failed"
	switch {
	case errors.Is(e, ErrFileUnauthorized):
		code = "file_unauthorized"
	case errors.Is(e, ErrFileStale):
		code = "file_stale"
	case errors.Is(e, ErrFileBusy):
		code = "file_busy"
	case errors.Is(e, ErrFileLimit):
		code = "file_limit"
	case errors.Is(e, ErrFileIO):
		code = "file_io"
	case errors.Is(e, ErrFileIncomplete):
		code = "file_incomplete"
	case errors.Is(e, desktop.ErrStaleInputGeometry):
		code = "digitizer-stale"
	case errors.Is(e, desktop.ErrInvalidContact):
		code = "digitizer-invalid"
	case errors.Is(e, ErrSemanticStale):
		code = "semantic-stale"
	case errors.Is(e, ErrSemanticDenied):
		code = "semantic-denied"
	case errors.Is(e, ErrSemanticUnavailable):
		code = "semantic-unavailable"
	case errors.Is(e, desktop.ErrCursorUnavailable):
		code = "cursor-unavailable"
	case errors.Is(e, ErrUnsupported), errors.Is(e, desktop.ErrUnsupportedInput), errors.Is(e, desktop.ErrUnsupportedClipboard), errors.Is(e, desktop.ErrUnsupportedDisplayMode), errors.Is(e, desktop.ErrUnsupportedTarget):
		code = "unsupported"
	case errors.Is(e, ErrUntrusted):
		code = "untrusted"
	case errors.Is(e, ErrProtocol):
		code = "protocol"
	case errors.Is(e, ErrClosed), errors.Is(e, io.ErrClosedPipe), errors.Is(e, io.EOF):
		code = "closed"
	case errors.Is(e, context.DeadlineExceeded):
		code = "timeout"
	case errors.Is(e, context.Canceled):
		code = "aborted"
	case errors.Is(e, desktop.ErrControlBusy):
		code = "control-busy"
	case errors.Is(e, desktop.ErrPermissionRequired):
		code = "permission-denied"
	case errors.Is(e, desktop.ErrInvalidClipboard):
		code = "invalid-argument"
	}
	return ErrorDetails{code, e.Error()}
}

func failureBody(e error) []byte {
	failure := DescribeError(e)
	if len(failure.Message) > 1024 {
		failure.Message = failure.Message[:1024]
	}
	b, _ := json.Marshal(remoteFailure{failure.Code, failure.Message})
	return b
}
func jsonBody(v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	if len(b) > MaxControlBytes {
		return nil, ErrProtocol
	}
	return b, nil
}
func parseJSON(b []byte, v any) error {
	if len(b) > MaxControlBytes {
		return ErrProtocol
	}
	if e := json.Unmarshal(b, v); e != nil {
		return fmt.Errorf("%w: invalid structured control payload", ErrProtocol)
	}
	return nil
}
func clipboardBody(s desktop.ClipboardSnapshot) ([]byte, error) {
	if e := s.Content.Validate(); e != nil {
		return nil, e
	}
	b := make([]byte, 12+len(s.Content.Text)+len(s.Content.PNG))
	binary.BigEndian.PutUint64(b, s.Sequence)
	binary.BigEndian.PutUint32(b[8:], uint32(len(s.Content.Text)))
	copy(b[12:], s.Content.Text)
	copy(b[12+len(s.Content.Text):], s.Content.PNG)
	return b, nil
}
func parseClipboard(b []byte) (desktop.ClipboardSnapshot, error) {
	if len(b) < 12 || len(b) > desktop.MaxClipboardBytes+12 {
		return desktop.ClipboardSnapshot{}, ErrProtocol
	}
	n := int(binary.BigEndian.Uint32(b[8:]))
	if n < 0 || n > len(b)-12 {
		return desktop.ClipboardSnapshot{}, ErrProtocol
	}
	c := desktop.ClipboardContent{Text: string(b[12 : 12+n]), PNG: append([]byte(nil), b[12+n:]...)}
	if e := c.Validate(); e != nil {
		return desktop.ClipboardSnapshot{}, e
	}
	return desktop.ClipboardSnapshot{Sequence: binary.BigEndian.Uint64(b), Content: c}, nil
}
func cursorBody(c desktop.Cursor) ([]byte, error) {
	if e := c.Validate(); e != nil {
		return nil, e
	}
	w, h := 0, 0
	if c.Shape != nil {
		w, h = c.Shape.Bounds().Dx(), c.Shape.Bounds().Dy()
	}
	b := make([]byte, 36+w*h*4)
	binary.BigEndian.PutUint64(b, c.ShapeID)
	binary.BigEndian.PutUint32(b[8:], uint32(int32(c.Hotspot.X)))
	binary.BigEndian.PutUint32(b[12:], uint32(int32(c.Hotspot.Y)))
	binary.BigEndian.PutUint32(b[16:], uint32(int32(c.Position.X)))
	binary.BigEndian.PutUint32(b[20:], uint32(int32(c.Position.Y)))
	if c.Visible {
		b[24] = 1
	}
	binary.BigEndian.PutUint32(b[28:], uint32(w))
	binary.BigEndian.PutUint32(b[32:], uint32(h))
	for y := 0; y < h; y++ {
		copy(b[36+y*w*4:], c.Shape.Pix[y*c.Shape.Stride:y*c.Shape.Stride+w*4])
	}
	return b, nil
}
func parseCursor(b []byte) (desktop.Cursor, error) {
	if len(b) < 36 || b[24] > 1 || b[25] != 0 || b[26] != 0 || b[27] != 0 {
		return desktop.Cursor{}, ErrProtocol
	}
	w, h := int(binary.BigEndian.Uint32(b[28:])), int(binary.BigEndian.Uint32(b[32:]))
	if w < 0 || h < 0 || w > desktop.MaxCursorDimension || h > desktop.MaxCursorDimension || len(b) != 36+w*h*4 || (w == 0) != (h == 0) {
		return desktop.Cursor{}, ErrProtocol
	}
	c := desktop.Cursor{ShapeID: binary.BigEndian.Uint64(b), Hotspot: image.Pt(int(int32(binary.BigEndian.Uint32(b[8:]))), int(int32(binary.BigEndian.Uint32(b[12:])))), Position: image.Pt(int(int32(binary.BigEndian.Uint32(b[16:]))), int(int32(binary.BigEndian.Uint32(b[20:])))), Visible: b[24] == 1}
	if w != 0 {
		c.Shape = &image.NRGBA{Pix: append([]byte(nil), b[36:]...), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	}
	return c, c.Validate()
}
func validText(b []byte) bool { return len(b) <= MaxControlBytes && utf8.Valid(b) }
