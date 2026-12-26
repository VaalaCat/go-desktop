package client

import (
	"bytes"
	"errors"
	"image/png"
	"net"
	"strings"

	"github.com/VaalaCat/go-desktop/desktop"
	safeclip "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	grdp "github.com/VaalaCat/go-desktop/protocol/rdp/internal/clientwire"
)

// ClipboardFormats describes the remote advertisement. Image indicates
// PNG/DIB was announced, not that its data was fetched. File metadata and
// file contents are intentionally not requested or exposed.
type ClipboardFormats struct {
	Sequence           uint64
	Text, Image, Files bool
}

type ClipboardResult struct {
	Content desktop.ClipboardContent
	Err     error
}

var ErrClipboardBusy = errors.New("rdp: clipboard request already pending")

const maxClipboardOfferPixels = 4 << 20 // bound the upstream DIB expansion (16MiB)

// This state and the upstream callbacks are serialized by Client.pumpMu;
// callbacks are installed before Connect and execute synchronously in its
// receive pump. No user callback is invoked with that lock held.
type clipboardState struct {
	formats     ClipboardFormats
	changed     chan struct{}
	pending     chan ClipboardResult
	closed      bool
	allowFiles  bool
	fileList    chan FileListResult
	fileChunk   chan FileChunkResult
	fileSize    chan FileSizeResult
	remoteFiles []safeclip.FileInfo
}

func newClipboardState() *clipboardState { return &clipboardState{changed: make(chan struct{})} }
func (s *clipboardState) announce(f grdp.ClipboardFormats) {
	if s.closed {
		return
	}
	s.formats.Sequence++
	s.formats.Text, s.formats.Image, s.formats.Files = f.Text, f.Image, f.Files && s.allowFiles
	s.remoteFiles = nil
	close(s.changed)
	s.changed = make(chan struct{})
}
func (s *clipboardState) finish(content desktop.ClipboardContent, err error) {
	if s.pending == nil {
		return
	}
	s.pending <- ClipboardResult{Content: content, Err: err}
	close(s.pending)
	s.pending = nil
}
func (s *clipboardState) close() {
	if s.closed {
		return
	}
	s.closed = true
	close(s.changed)
	s.finish(desktop.ClipboardContent{}, net.ErrClosed)
	s.finishFileList(FileListResult{Err: net.ErrClosed})
	s.finishFileChunk(FileChunkResult{Err: net.ErrClosed})
	s.finishFileSize(FileSizeResult{Err: net.ErrClosed})
}

func (c *Client) ClipboardReady() bool {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	return c.clipboard != nil && !c.clipboard.closed && c.c.ClipboardReady()
}

// ClipboardFormats observes the latest advertisement without reading its
// data. Its notification channel closes when a new offer arrives or the
// client closes. As with frames, the caller must keep pumping ReadFrame.
func (c *Client) ClipboardFormats() (ClipboardFormats, <-chan struct{}, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if c.clipboard == nil {
		return ClipboardFormats{}, nil, desktop.ErrUnsupportedClipboard
	}
	if c.clipboard.closed {
		return ClipboardFormats{}, nil, net.ErrClosed
	}
	return c.clipboard.formats, c.clipboard.changed, nil
}

// RequestClipboardText explicitly requests the announced remote text.
// The returned channel completes asynchronously during ReadFrame pumping.
// At most one request is outstanding; the caller may abandon waiting without
// buffering arbitrary requests. No image/file data is requested.
func (c *Client) RequestClipboardText() (<-chan ClipboardResult, error) {
	return c.requestClipboard(true, false)
}

// RequestClipboardImage explicitly pulls a bounded PNG or DIB offer.
func (c *Client) RequestClipboardImage() (<-chan ClipboardResult, error) {
	return c.requestClipboard(false, true)
}

// RequestClipboard requests both advertised text and image formats, without
// reading or mutating the local operating system clipboard.
func (c *Client) RequestClipboard() (<-chan ClipboardResult, error) {
	return c.requestClipboard(true, true)
}

func (c *Client) requestClipboard(text, image bool) (<-chan ClipboardResult, error) {
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	s := c.clipboard
	if s == nil {
		return nil, desktop.ErrUnsupportedClipboard
	}
	if s.closed {
		return nil, net.ErrClosed
	}
	text = text && s.formats.Text
	image = image && s.formats.Image
	if !c.c.ClipboardReady() || (!text && !image) {
		return nil, desktop.ErrUnsupportedClipboard
	}
	if s.pending != nil || s.fileList != nil {
		return nil, ErrClipboardBusy
	}
	result := make(chan ClipboardResult, 1)
	s.pending = result
	err := c.c.ReadClipboard(grdp.ClipboardFormats{Text: text, Image: image}, func(data *grdp.Clipboard, err error) {
		content := desktop.ClipboardContent{}
		if err == nil {
			if data == nil {
				err = desktop.ErrInvalidClipboard
			} else {
				content.Text = data.Text
				content.PNG = data.PNG
				if image && len(content.PNG) == 0 {
					err = desktop.ErrInvalidClipboard
				}
				err = errors.Join(err, content.Validate())
				if strings.ContainsRune(content.Text, 0) {
					err = desktop.ErrInvalidClipboard
				}
			}
		}
		if err != nil {
			content = desktop.ClipboardContent{}
		}
		s.finish(content, err)
	})
	if err != nil {
		s.finish(desktop.ClipboardContent{}, err)
		return nil, err
	}
	return result, nil
}

// SetClipboard offers caller-owned UTF-8 text and/or validated PNG to the
// remote clipboard. The remote peer may request those offered bytes later;
// no local system clipboard is read. A blank content clears this offer (it
// cannot guarantee that a peer also clears its own clipboard). Only text/image
// formats are placed in the offer, never files.
func (c *Client) SetClipboard(content desktop.ClipboardContent) error {
	if c.clipboard == nil {
		return desktop.ErrUnsupportedClipboard
	}
	offer, err := prepareOffer(content)
	if err != nil {
		return err
	}
	c.pumpMu.Lock()
	defer c.pumpMu.Unlock()
	if c.clipboard.closed {
		return net.ErrClosed
	}
	if !c.c.ClipboardReady() {
		return desktop.ErrUnsupportedClipboard
	}
	return c.c.SetClipboardData(offer)
}
func prepareOffer(content desktop.ClipboardContent) (*grdp.Clipboard, error) {
	if strings.ContainsRune(content.Text, 0) {
		return nil, desktop.ErrInvalidClipboard
	}
	if e := content.Validate(); e != nil {
		return nil, e
	}
	out := &grdp.Clipboard{Text: content.Text}
	if len(content.PNG) > 0 {
		// Upstream offers both PNG and a generated 32bpp DIB. Bound pixels
		// before Decode to limit expansion of both forms.
		cfg, e := png.DecodeConfig(bytes.NewReader(content.PNG))
		if e != nil || int64(cfg.Width)*int64(cfg.Height) > maxClipboardOfferPixels {
			return nil, desktop.ErrInvalidClipboard
		}
		owned := bytes.Clone(content.PNG)
		img, e := png.Decode(bytes.NewReader(owned))
		if e != nil {
			return nil, desktop.ErrInvalidClipboard
		}
		out.PNG, out.Image = owned, img
	}
	return out, nil
}
