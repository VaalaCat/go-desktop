package server

import (
	"strings"
	"sync"

	"github.com/VaalaCat/go-desktop/desktop"
	yard "github.com/tailscale/yardparty/rdp"
)

// Clipboard explicitly supplies host-owned clipboard interfaces for one
// authorized RDP session. Read and write can be enabled independently.
// The default wire transfers text; AllowImageClipboard opts into rich formats.
type Clipboard struct {
	Source desktop.ClipboardSource
	Sink   desktop.ClipboardSink
}

type clipboardAdapter struct {
	*adapter
	clipboard Clipboard
	rich      bool
	clipMu    sync.Mutex
	sequence  uint32
	text      string
	haveText  bool
	changed   <-chan struct{}
	content   desktop.ClipboardContent
}

var _ yard.Clipboard = (*clipboardAdapter)(nil)

func (a *clipboardAdapter) updateClipboard() {
	if a.clipboard.Source == nil {
		return
	}
	if a.changed != nil {
		select {
		case <-a.changed:
		default:
			return
		}
	}
	s, changed, err := a.clipboard.Source.ClipboardSnapshot(a.ctx)
	if err != nil || s.Sequence == 0 {
		a.haveText = false
		a.content = desktop.ClipboardContent{}
		a.changed = nil
		a.text = ""
		return
	}
	a.sequence = uint32(s.Sequence)
	a.changed = changed
	if a.rich && s.Content.Validate() == nil && !strings.ContainsRune(s.Content.Text, 0) {
		a.content = s.Content
	} else {
		a.content = desktop.ClipboardContent{}
	}
	// Keep text independent from optional rich formats; no file data.
	content := desktop.ClipboardContent{Text: s.Content.Text}
	a.haveText = content.Validate() == nil && s.Content.Text != "" && !strings.ContainsRune(s.Content.Text, 0)
	if a.haveText {
		a.text = content.Text
	} else {
		a.text = ""
	}
}
func (a *clipboardAdapter) ClipboardSequence() uint32 {
	a.clipMu.Lock()
	defer a.clipMu.Unlock()
	a.updateClipboard()
	return a.sequence
}
func (a *clipboardAdapter) ClipboardText() (string, bool) {
	a.clipMu.Lock()
	defer a.clipMu.Unlock()
	a.updateClipboard()
	return a.text, a.haveText
}
func (a *clipboardAdapter) SetClipboardText(text string) (uint32, error) {
	a.clipMu.Lock()
	defer a.clipMu.Unlock()
	if a.clipboard.Sink == nil {
		return a.sequence, desktop.ErrUnsupportedClipboard
	}
	if strings.ContainsRune(text, 0) {
		return a.sequence, desktop.ErrInvalidClipboard
	}
	content := desktop.ClipboardContent{Text: text}
	if err := content.Validate(); err != nil {
		return a.sequence, err
	}
	if err := a.clipboard.Sink.SetClipboard(a.ctx, content); err != nil {
		return a.sequence, err
	}
	a.changed = nil
	a.updateClipboard()
	return a.sequence, nil
}

// ClipboardContent returns a validated caller-owned snapshot for rich RDP.
func (a *clipboardAdapter) ClipboardContent() desktop.ClipboardContent {
	a.clipMu.Lock()
	defer a.clipMu.Unlock()
	if a.clipboard.Source == nil {
		return desktop.ClipboardContent{}
	}
	a.updateClipboard()
	if !a.rich {
		return desktop.ClipboardContent{Text: a.text}
	}
	return a.content.Clone()
}
func (a *clipboardAdapter) SetClipboardContent(content desktop.ClipboardContent) (uint32, error) {
	a.clipMu.Lock()
	defer a.clipMu.Unlock()
	if a.clipboard.Sink == nil {
		return a.sequence, desktop.ErrUnsupportedClipboard
	}
	if content.Validate() != nil || (!a.rich && len(content.PNG) > 0) || strings.ContainsRune(content.Text, 0) {
		return a.sequence, desktop.ErrInvalidClipboard
	}
	if err := a.clipboard.Sink.SetClipboard(a.ctx, content); err != nil {
		return a.sequence, err
	}
	a.changed = nil
	a.updateClipboard()
	return a.sequence, nil
}
