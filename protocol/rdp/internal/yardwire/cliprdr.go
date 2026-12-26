// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package rdp

import (
	"encoding/binary"
	"fmt"
	"github.com/VaalaCat/go-desktop/desktop"
	safeclip "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	wire "github.com/gen2brain/rdp/cliprdr"
	upstream "github.com/tailscale/yardparty/rdp"
	"sync"
	"unicode/utf16"
)

// This file implements text clipboard sharing over the "cliprdr" static
// virtual channel ([MS-RDPECLIP]).

type Clipboard = upstream.Clipboard

// CLIPRDR message types.
const (
	cbMonitorReady       = 1
	cbFormatList         = 2
	cbFormatListResponse = 3
	cbFormatDataRequest  = 4
	cbFormatDataResponse = 5
	cbTempDirectory      = 6
	cbClipCaps           = 7
	cbLockClipdata       = 10
	cbUnlockClipdata     = 11
)

// CLIPRDR message flags.
const (
	cbResponseOK   = 0x0001
	cbResponseFail = 0x0002
)

const (
	cbCapsTypeGeneral     = 1
	cbCapsVersion2        = 2
	cbUseLongFormatNames  = 0x00000002
	cfUnicodeText         = 13
	maxClipboardTextBytes = 16 << 20
)

// cliprdr is the per-connection clipboard channel state.
type cliprdr struct {
	richImage          bool
	filePeer           bool
	c                  *conn
	vc                 *vchannel
	cb                 Clipboard
	rich               ContentClipboard
	incoming           richClipboardState
	offered            desktop.ClipboardContent
	files              *safeclip.FileExchange
	offeredFiles       []safeclip.OfferedFile
	offeredFileSeq     uint64
	fileManifestServed bool
	lastFileSeq        uint64
	sendMu             sync.Mutex

	mu         sync.Mutex
	ready      bool   // client has sent its capabilities or format list
	longNames  bool   // both sides use long format names
	lastSeq    uint32 // last local clipboard sequence handled
	requesting bool   // a Format Data Request is outstanding
}

func newCliprdr(c *conn, vc *vchannel, cb Clipboard) *cliprdr {
	cr := &cliprdr{c: c, vc: vc, cb: cb, lastSeq: cb.ClipboardSequence()}
	vc.handler = cr.handle
	return cr
}

func cliprdrPDU(typ, flags uint16, body []byte) []byte {
	b := make([]byte, 8, 8+len(body))
	binary.LittleEndian.PutUint16(b, typ)
	binary.LittleEndian.PutUint16(b[2:], flags)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(body)))
	return append(b, body...)
}

func (cr *cliprdr) sendRaw(data []byte) error {
	cr.sendMu.Lock()
	defer cr.sendMu.Unlock()
	return cr.c.writeVChannel(cr.vc, data)
}
func (cr *cliprdr) send(typ, flags uint16, body []byte) error {
	return cr.sendRaw(cliprdrPDU(typ, flags, body))
}

// start sends the server's capabilities and Monitor Ready, beginning the
// clipboard exchange.
func (cr *cliprdr) start() error {
	w := &writer{}
	w.u16(1) // cCapabilitiesSets
	w.u16(0) // pad
	w.u16(cbCapsTypeGeneral)
	w.u16(12) // lengthCapability
	w.u32(cbCapsVersion2)
	capFlags := uint32(cbUseLongFormatNames)
	if cr.files != nil {
		capFlags |= wire.CapStreamFileclip | wire.CapFileclipNoFilePaths | wire.CapHugeFileSupport
	}
	w.u32(capFlags)
	if err := cr.send(cbClipCaps, 0, w.b); err != nil {
		return err
	}
	return cr.send(cbMonitorReady, 0, nil)
}

func (cr *cliprdr) handle(msg []byte) error {
	r := &reader{b: msg}
	typ := r.u16()
	flags := r.u16()
	n := int(r.u32())
	body := r.take(n)
	if r.err != nil {
		return fmt.Errorf("cliprdr: short PDU: %w", r.err)
	}
	switch typ {
	case cbClipCaps:
		br := &reader{b: body}
		count := int(br.u16())
		br.u16()
		for range count {
			ctype := br.u16()
			clen := int(br.u16())
			cbody := &reader{b: br.take(clen - 4)}
			if ctype == cbCapsTypeGeneral {
				cbody.u32() // version
				gf := cbody.u32()
				cr.mu.Lock()
				cr.longNames = gf&cbUseLongFormatNames != 0
				cr.filePeer = gf&wire.CapStreamFileclip != 0
				cr.mu.Unlock()
			}
		}
		cr.c.vlogf("cliprdr: client caps, long names=%v", cr.longNames)
		cr.setReady()
	case cbTempDirectory, cbLockClipdata, cbUnlockClipdata, cbFormatListResponse:
		// Nothing to do.
	case wire.MsgFileContentsReq:
		if cr.files != nil {
			return cr.serveFileRequest(body)
		}
	case wire.MsgFileContentsResp:
		if cr.files != nil {
			return cr.receiveFileResponse(body, flags)
		}
	case cbFormatList:
		if cr.rich != nil {
			return cr.richOffer(body, flags)
		}
		formats := cr.parseFormatList(body)
		cr.c.vlogf("cliprdr: client format list %v", formats)
		if err := cr.send(cbFormatListResponse, cbResponseOK, nil); err != nil {
			return err
		}
		cr.setReady()
		for _, f := range formats {
			if f == cfUnicodeText {
				cr.mu.Lock()
				cr.requesting = true
				cr.mu.Unlock()
				return cr.send(cbFormatDataRequest, 0, binary.LittleEndian.AppendUint32(nil, cfUnicodeText))
			}
		}
	case cbFormatDataRequest:
		if cr.rich != nil {
			return cr.richDataRequest(body)
		}
		var fmtID uint32
		if len(body) >= 4 {
			fmtID = binary.LittleEndian.Uint32(body)
		}
		text, ok := cr.cb.ClipboardText()
		if fmtID != cfUnicodeText || !ok {
			return cr.send(cbFormatDataResponse, cbResponseFail, nil)
		}
		return cr.send(cbFormatDataResponse, cbResponseOK, encodeUTF16Z(text))
	case cbFormatDataResponse:
		if cr.rich != nil {
			return cr.richDataResponse(body, flags)
		}
		cr.mu.Lock()
		wasRequesting := cr.requesting
		cr.requesting = false
		cr.mu.Unlock()
		if !wasRequesting || flags&cbResponseOK == 0 {
			return nil
		}
		if len(body) > maxClipboardTextBytes {
			return nil
		}
		seq, err := cr.cb.SetClipboardText(utf16String(body))
		if err != nil {
			cr.c.vlogf("cliprdr: setting clipboard: %v", err)
			return nil
		}
		cr.mu.Lock()
		cr.lastSeq = seq
		cr.mu.Unlock()
		cr.c.vlogf("cliprdr: copied %d bytes of text from client", len(body))
	default:
		cr.c.vlogf("cliprdr: ignoring message type %d", typ)
	}
	return nil
}

func (cr *cliprdr) setReady() {
	cr.mu.Lock()
	cr.ready = true
	cr.mu.Unlock()
}

// parseFormatList returns the format IDs in a Format List PDU body.
func (cr *cliprdr) parseFormatList(b []byte) []uint32 {
	cr.mu.Lock()
	long := cr.longNames
	cr.mu.Unlock()
	var ids []uint32
	r := &reader{b: b}
	for r.len() >= 4 {
		ids = append(ids, r.u32())
		if !long {
			r.skip(32) // short format name
			continue
		}
		// Long format name: NUL-terminated UTF-16.
		for r.len() >= 2 && r.u16() != 0 {
		}
	}
	return ids
}

// poll checks whether the local clipboard changed and, if it now holds
// text, announces it to the client.
func (cr *cliprdr) poll() error {
	seq := cr.cb.ClipboardSequence()
	var fileSeq uint64
	if cr.files != nil {
		fileSeq = cr.files.LocalSequence()
	}
	cr.mu.Lock()
	if !cr.ready || seq == cr.lastSeq && fileSeq == cr.lastFileSeq {
		cr.mu.Unlock()
		return nil
	}
	cr.lastSeq = seq
	cr.lastFileSeq = fileSeq
	long := cr.longNames
	cr.mu.Unlock()
	if cr.rich != nil {
		return cr.announceRich(long)
	}
	if _, ok := cr.cb.ClipboardText(); !ok {
		return nil
	}
	w := &writer{}
	w.u32(cfUnicodeText)
	if long {
		w.u16(0) // empty name for a standard format
	} else {
		w.zeros(32)
	}
	cr.c.vlogf("cliprdr: announcing local clipboard text")
	return cr.send(cbFormatList, 0, w.b)
}

func encodeUTF16Z(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 0, 2*len(u)+2)
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return append(b, 0, 0)
}
