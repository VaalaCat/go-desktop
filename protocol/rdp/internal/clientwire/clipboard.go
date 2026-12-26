// Copyright 2026 The casbin Authors. All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Modified by go-desktop: validate remote clipboard bounds before decode.
package rdp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"io"
	"time"

	safeclip "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	"github.com/gen2brain/rdp/cliprdr"
)

// Clipboard is what one end has copied: text, an image, files, or several of
// them at once.
type Clipboard struct {
	Text string
	// Image is the copied image. PNG is the same image PNG-encoded, when the
	// end that copied it had it as such.
	Image image.Image
	PNG   []byte
	Files []ClipboardFile
}

// ClipboardFile is a copied file or directory. Name is its path relative to
// the copied selection, with backslashes.
type ClipboardFile struct {
	Name      string
	Size      int64 // -1 when the remote host did not say
	Dir       bool
	WriteTime time.Time
	// Content is read when the remote host pastes an offered file.
	Content io.ReaderAt
}

// Format IDs this client gives the registered formats it offers.
const (
	clipFormatPNG          = 0xC0A0
	clipFormatFiles        = 0xC0A1
	clipFormatFileContents = 0xC0A2
)

// The largest file range handed to the remote host in one response.
const maxClipboardFileChunk = 16 << 20

type clipKind int

const (
	clipText clipKind = iota
	clipPNG
	clipDIB
	clipFiles
)

// ClipboardFormats tells which formats a clipboard holds.
type ClipboardFormats struct {
	Text, Image, Files bool
}

var (
	errClipboardChanged = errors.New("rdp: the remote clipboard changed")
	errClipboardRefused = errors.New("rdp: the remote host did not give the clipboard data")
)

type clipFetch struct {
	gen    int
	kind   clipKind
	format uint32
	read   *clipRead
}

type clipRead struct {
	data    *Clipboard
	pending int
	err     error
	done    func(data *Clipboard, err error)
}

type remoteFormats struct {
	text, png, dib, files uint32
}

// clipState is the clipboard (MS-RDPECLIP) state of a connection.
type clipState struct {
	useLong  bool // long format names negotiated with the server
	ready    bool // the monitor-ready handshake completed
	capsSent bool // client capabilities PDU has been sent

	// what is offered to the remote host
	offer              *Clipboard
	offerDIB           []byte
	fileManifestServed bool

	// what is being read from the remote clipboard, one format at a time
	gen      int
	remote   remoteFormats
	queue    []clipFetch
	inflight *clipFetch

	nextStream uint32
	streams    map[uint32]func(data []byte, ok bool)
}

// handleCliprdr advances the clipboard (MS-RDPECLIP) state machine for one
// reassembled cliprdr PDU. It runs in the PumpUpdates read goroutine.
func (c *Client) handleCliprdr(data []byte) {
	msg, err := cliprdr.Parse(data)
	if err != nil {
		return
	}
	clip := &c.vc.clip
	switch msg.Type {
	case cliprdr.MsgMonitorReady:
		clip.ready = true
		// The Windows client sends its capabilities in response to the server's
		// Capabilities PDU (which precedes Monitor Ready); Monitor Ready then
		// triggers the format list. If the server sent no capabilities, send ours
		// here as a fallback.
		if !clip.capsSent {
			c.sendClipboardCaps()
		}
		c.sendOfferedFormatList()

	case cliprdr.MsgClipCaps:
		// Long format names are used only if both ends advertise them. Reply with
		// our capabilities now, the way the Windows client does.
		clip.useLong = cliprdr.ServerSupportsLongFormat(msg.Body)
		c.sendClipboardCaps()

	case cliprdr.MsgFormatList:
		// The remote clipboard changed. Acknowledge, then read what it offers.
		formats, err := safeclip.ParseOfferFormats(msg.Body, clip.useLong, msg.Flags)
		if err != nil {
			_ = c.sendCliprdr(cliprdr.BuildFormatListResponse(false))
			c.fetchRemoteClipboard(nil)
			return
		}
		_ = c.sendCliprdr(cliprdr.BuildFormatListResponse(true))
		c.fetchRemoteClipboard(formats)

	case cliprdr.MsgFormatListResponse:
		if msg.Flags&cliprdr.FlagResponseOK != 0 && clip.offer != nil && c.OnClipboardOffered != nil {
			c.OnClipboardOffered()
		}

	case cliprdr.MsgFormatDataRequest:
		// The remote host wants the data for a format we offered.
		id, err := cliprdr.ParseFormatDataRequest(msg.Body)
		if err != nil {
			return
		}
		data, ok := c.offeredFormatData(id)
		_ = c.sendCliprdr(cliprdr.BuildFormatDataResponse(ok, data))

	case cliprdr.MsgFormatDataResponse:
		fetch := clip.inflight
		clip.inflight = nil
		if fetch != nil {
			switch {
			case fetch.gen != clip.gen:
				fetch.read.finish(errClipboardChanged)
			case msg.Flags&cliprdr.FlagResponseOK == 0:
				fetch.read.finish(errClipboardRefused)
			default:
				fetch.read.finish(applyRemoteFormat(fetch.read.data, fetch.kind, msg.Body))
			}
		}
		c.nextClipboardFetch()

	case cliprdr.MsgFileContentsReq:
		req, err := cliprdr.ParseFileContentsRequest(msg.Body)
		if err != nil {
			return
		}
		data, ok := c.offeredFileContents(req)
		_ = c.sendCliprdr(cliprdr.BuildFileContentsResponse(ok, req.StreamID, data))

	case cliprdr.MsgFileContentsResp:
		streamID, data, err := cliprdr.ParseFileContentsResponse(msg.Body)
		if err != nil {
			return
		}
		if done := clip.streams[streamID]; done != nil {
			delete(clip.streams, streamID)
			done(data, msg.Flags&cliprdr.FlagResponseOK != 0)
		}
	}
}

// sendClipboardCaps sends the client clipboard capabilities PDU.
func (c *Client) sendClipboardCaps() {
	flags := uint32(0)
	if c.AllowFileClipboard {
		flags = uint32(cliprdr.CapStreamFileclip | cliprdr.CapFileclipNoFilePaths | cliprdr.CapHugeFileSupport)
	}
	if c.vc.clip.useLong {
		flags |= 0x2 // CB_USE_LONG_FORMAT_NAMES
	}
	_ = c.sendCliprdr(cliprdr.BuildCapsFlags(flags))
	c.vc.clip.capsSent = true
}

// fetchRemoteClipboard reads the formats of a new remote clipboard that the
// callbacks want, one request at a time, and hands them over once all came.
func (c *Client) fetchRemoteClipboard(formats []cliprdr.Format) {
	clip := &c.vc.clip
	clip.gen++
	clip.remote = remoteFormats{}
	for _, f := range formats {
		switch {
		case f.ID == cliprdr.CfUnicodeText:
			clip.remote.text = f.ID
		case f.ID == cliprdr.CfDib || f.ID == 17:
			clip.remote.dib = f.ID
		case f.Name == cliprdr.FormatPNG && f.ID >= 0xc000 && f.ID <= 0xffff:
			clip.remote.png = f.ID
		case c.AllowFileClipboard && f.Name == cliprdr.FormatFileGroup && f.ID >= 0xc000 && f.ID <= 0xffff:
			clip.remote.files = f.ID
		}
	}

	queued := clip.queue
	clip.queue = nil
	for _, fetch := range queued {
		fetch.read.finish(errClipboardChanged)
	}

	if c.OnClipboardFormats != nil {
		c.OnClipboardFormats(ClipboardFormats{
			Text:  clip.remote.text != 0,
			Image: clip.remote.png != 0 || clip.remote.dib != 0,
			Files: clip.remote.files != 0,
		})
		return
	}
	if c.OnClipboard == nil && c.OnClipboardData == nil {
		return
	}
	want := ClipboardFormats{Text: true}
	if c.OnClipboardData != nil {
		want.Files = clip.remote.files != 0
		want.Image = !want.Files
	}
	c.readClipboard(want, c.deliverClipboard)
}

func (c *Client) deliverClipboard(data *Clipboard, err error) {
	if errors.Is(err, errClipboardChanged) {
		return
	}
	if c.OnClipboardData != nil {
		c.OnClipboardData(data)
	} else if c.OnClipboard != nil && data.Text != "" {
		c.OnClipboard(data.Text)
	}
}

// ReadClipboard reads the given formats of the remote clipboard.
func (c *Client) ReadClipboard(want ClipboardFormats, done func(data *Clipboard, err error)) error {
	if c.vc == nil {
		return errors.New("rdp: no clipboard channel")
	}
	c.readClipboard(want, done)
	return nil
}

func (c *Client) readClipboard(want ClipboardFormats, done func(data *Clipboard, err error)) {
	clip := &c.vc.clip
	read := &clipRead{data: &Clipboard{}, done: done}
	add := func(kind clipKind, format uint32) {
		read.pending++
		clip.queue = append(clip.queue, clipFetch{gen: clip.gen, kind: kind, format: format, read: read})
	}
	if want.Text && clip.remote.text != 0 {
		add(clipText, clip.remote.text)
	}
	if want.Image {
		switch {
		case clip.remote.png != 0:
			add(clipPNG, clip.remote.png)
		case clip.remote.dib != 0:
			add(clipDIB, clip.remote.dib)
		}
	}
	if want.Files && clip.remote.files != 0 {
		add(clipFiles, clip.remote.files)
	}
	if read.pending == 0 {
		done(read.data, nil)
		return
	}
	c.nextClipboardFetch()
}

func (r *clipRead) finish(err error) {
	if r.err == nil {
		r.err = err
	}
	r.pending--
	if r.pending == 0 {
		r.done(r.data, r.err)
	}
}

// nextClipboardFetch requests the next pending format.
func (c *Client) nextClipboardFetch() {
	clip := &c.vc.clip
	if clip.inflight != nil || len(clip.queue) == 0 {
		return
	}
	fetch := clip.queue[0]
	clip.queue = clip.queue[1:]
	clip.inflight = &fetch
	_ = c.sendCliprdr(cliprdr.BuildFormatDataRequest(fetch.format))
}

func applyRemoteFormat(result *Clipboard, kind clipKind, data []byte) error {
	if len(data) > 16<<20 {
		return safeclip.ErrInvalidPDU
	}
	switch kind {
	case clipText:
		result.Text = cliprdr.DecodeText(data)
	case clipPNG, clipDIB:
		format := safeclip.PNG
		if kind == clipDIB {
			format = safeclip.DIB
		}
		content, err := safeclip.DecodeImage(format, data)
		if err != nil {
			return err
		}
		result.PNG = content.PNG
	case clipFiles:
		files, err := safeclip.DecodeFileList(data)
		if err != nil {
			return err
		}
		for _, f := range files {
			result.Files = append(result.Files, ClipboardFile{Name: f.Name, Size: f.Size, Dir: f.Dir, WriteTime: f.WriteTime})
		}
	}
	return nil
}

// sendOfferedFormatList announces the formats of what is offered, or an empty
// list when nothing is.
func (c *Client) sendOfferedFormatList() {
	var formats []cliprdr.Format
	if offer := c.vc.clip.offer; offer != nil {
		if offer.Text != "" {
			formats = append(formats, cliprdr.Format{ID: cliprdr.CfUnicodeText})
		}
		if offer.Image != nil {
			formats = append(formats, cliprdr.Format{ID: cliprdr.CfDib}, cliprdr.Format{ID: clipFormatPNG, Name: cliprdr.FormatPNG})
		}
		if len(offer.Files) > 0 {
			// The contents go through File Contents Requests, but Windows only
			// pastes files when this format is announced too.
			formats = append(formats, cliprdr.Format{ID: clipFormatFiles, Name: cliprdr.FormatFileGroup},
				cliprdr.Format{ID: clipFormatFileContents, Name: cliprdr.FormatFileContents})
		}
	}
	_ = c.sendCliprdr(cliprdr.BuildFormats(formats, c.vc.clip.useLong))
}

func (c *Client) offeredFormatData(id uint32) ([]byte, bool) {
	clip := &c.vc.clip
	offer := clip.offer
	if offer == nil {
		return nil, false
	}
	switch {
	case id == cliprdr.CfUnicodeText && offer.Text != "":
		return cliprdr.EncodeText(offer.Text), true
	case id == cliprdr.CfDib && offer.Image != nil:
		if clip.offerDIB == nil {
			clip.offerDIB = cliprdr.EncodeDIB(offer.Image)
		}
		return clip.offerDIB, true
	case id == clipFormatPNG && offer.Image != nil:
		if offer.PNG == nil {
			var buf bytes.Buffer
			if png.Encode(&buf, offer.Image) != nil {
				return nil, false
			}
			offer.PNG = buf.Bytes()
		}
		return offer.PNG, true
	case c.AllowFileClipboard && id == clipFormatFiles && len(offer.Files) > 0:
		clip.fileManifestServed = true
		descriptors := make([]cliprdr.FileDescriptor, len(offer.Files))
		for i, f := range offer.Files {
			descriptors[i] = cliprdr.FileDescriptor{Name: f.Name, Size: f.Size, Dir: f.Dir, WriteTime: f.WriteTime}
		}
		return cliprdr.BuildFileGroupDescriptor(descriptors), true
	}
	return nil, false
}

func (c *Client) offeredFileContents(req cliprdr.FileContentsRequest) ([]byte, bool) {
	offer := c.vc.clip.offer
	if !c.AllowFileClipboard || !c.vc.clip.fileManifestServed || offer == nil || req.Index < 0 || req.Index >= len(offer.Files) {
		return nil, false
	}
	file := offer.Files[req.Index]
	if req.Flags == cliprdr.FileContentsSize && req.Size == 8 {
		size := make([]byte, 8)
		binary.LittleEndian.PutUint64(size, uint64(max(file.Size, 0)))
		return size, true
	}
	if req.Flags != cliprdr.FileContentsRange || req.Size > safeclip.MaxFileChunk || file.Dir || file.Content == nil || req.Position < 0 || req.Position > file.Size {
		return nil, false
	}
	buf := make([]byte, min(int64(req.Size), maxClipboardFileChunk, max(file.Size-req.Position, 0)))
	n, err := file.Content.ReadAt(buf, req.Position)
	if n != len(buf) || err != nil && !errors.Is(err, io.EOF) {
		return nil, false
	}
	return buf[:n], true
}

// SetClipboard offers text to the remote host's clipboard. The remote host sees
// new clipboard content and pulls the text when it pastes. It is valid to call
// before or after the clipboard channel finishes initializing.
func (c *Client) SetClipboard(text string) error {
	return c.SetClipboardData(&Clipboard{Text: text})
}

// SetClipboardData offers text, an image and files to the remote host's
// clipboard; the remote host pulls each when something is pasted there, the
// files' contents with ReadAt calls on the goroutine pumping updates.
func (c *Client) SetClipboardData(data *Clipboard) error {
	if c.vc == nil {
		return nil
	}
	c.vc.clip.offer = data
	c.vc.clip.offerDIB = nil
	c.vc.clip.fileManifestServed = false
	if !c.vc.clip.ready {
		return nil // the format list goes out once monitor-ready arrives
	}
	c.sendOfferedFormatList()
	return nil
}

// ClipboardReady reports whether the clipboard channel finished its handshake.
func (c *Client) ClipboardReady() bool {
	return c.vc != nil && c.vc.clip.ready
}

// RequestClipboard asks the remote host for its clipboard text. The reply is
// delivered to OnClipboard. Normally this is driven automatically by the
// server's format list.
func (c *Client) RequestClipboard() error {
	if c.vc == nil {
		return nil
	}
	clip := &c.vc.clip
	read := &clipRead{data: &Clipboard{}, pending: 1, done: c.deliverClipboard}
	clip.queue = append(clip.queue, clipFetch{gen: clip.gen, kind: clipText, format: cliprdr.CfUnicodeText, read: read})
	c.nextClipboardFetch()
	return nil
}

// ReadClipboardFile reads up to size bytes at offset of file index of the
// files the remote host copied, as listed in the last OnClipboardData. done is
// called on the goroutine pumping updates; fewer bytes than asked mean the end
// of the file. Call it from that goroutine too.
func (c *Client) ReadClipboardFile(index int, offset int64, size int, done func(data []byte, err error)) error {
	return c.requestFileContents(cliprdr.FileContentsRequest{Index: index, Flags: cliprdr.FileContentsRange, Position: offset, Size: uint32(size)}, func(data []byte, ok bool) {
		if !ok {
			done(nil, errors.New("rdp: the remote host did not give the file contents"))
			return
		}
		done(data, nil)
	})
}

// ClipboardFileSize asks the remote host for the size of file index of the
// files it copied, for when its file list did not say.
func (c *Client) ClipboardFileSize(index int, done func(size int64, err error)) error {
	return c.requestFileContents(cliprdr.FileContentsRequest{Index: index, Flags: cliprdr.FileContentsSize, Size: 8}, func(data []byte, ok bool) {
		if !ok || len(data) < 8 {
			done(0, errors.New("rdp: the remote host did not give the file size"))
			return
		}
		done(int64(binary.LittleEndian.Uint64(data)), nil)
	})
}

func (c *Client) requestFileContents(req cliprdr.FileContentsRequest, done func(data []byte, ok bool)) error {
	if c.vc == nil {
		return errors.New("rdp: no clipboard channel")
	}
	clip := &c.vc.clip
	if clip.streams == nil {
		clip.streams = make(map[uint32]func(data []byte, ok bool))
	}
	clip.nextStream++
	req.StreamID = clip.nextStream
	clip.streams[req.StreamID] = done
	if err := c.sendCliprdr(cliprdr.BuildFileContentsRequest(req)); err != nil {
		delete(clip.streams, req.StreamID)
		return err
	}
	return nil
}
