package rdp

import (
	"bytes"
	"encoding/binary"
	"github.com/VaalaCat/go-desktop/desktop"
	safe "github.com/VaalaCat/go-desktop/protocol/rdp/cliprdr"
	wire "github.com/gen2brain/rdp/cliprdr"
	"image/png"
)

type ContentClipboard interface {
	ClipboardContent() desktop.ClipboardContent
	SetClipboardContent(desktop.ClipboardContent) (uint32, error)
}

const richPNGID = 0xc001
const richFileID = 0xc002
const richFileContentsID = 0xc003
const richFileManifest safe.ImageFormat = 255

type richFormat struct {
	id   uint32
	kind safe.ImageFormat
}
type richClipboardState struct {
	pending bool
	stale   bool
	active  richFormat
	queue   []richFormat
	content desktop.ClipboardContent
}

func (cr *cliprdr) richOffer(body []byte, flags uint16) error {
	cr.mu.Lock()
	long := cr.longNames
	filePeer := cr.filePeer
	cr.mu.Unlock()
	formats, err := safe.ParseOfferFormats(body, long, flags)
	if err != nil {
		return cr.send(cbFormatListResponse, cbResponseFail, nil)
	}
	if err = cr.send(cbFormatListResponse, cbResponseOK, nil); err != nil {
		return err
	}
	cr.setReady()
	if cr.files != nil {
		_ = cr.files.PublishRemote(nil)
	}
	s := &cr.incoming
	s.queue = s.queue[:0]
	s.content = desktop.ClipboardContent{}
	if s.pending {
		s.stale = true
	}
	var idPNG, idDIB uint32
	for _, f := range formats {
		switch {
		case f.ID == cfUnicodeText:
			s.queue = append(s.queue, richFormat{id: f.ID})
		case cr.richImage && (f.ID == wire.CfDib || f.ID == 17):
			idDIB = f.ID
		case cr.files != nil && filePeer && f.Name == wire.FormatFileGroup && f.ID >= 0xc000 && f.ID <= 0xffff:
			s.queue = append(s.queue, richFormat{f.ID, richFileManifest})
		case cr.richImage && f.Name == wire.FormatPNG && f.ID >= 0xc000 && f.ID <= 0xffff:
			idPNG = f.ID
		}
	}
	if idPNG != 0 {
		s.queue = append(s.queue, richFormat{idPNG, safe.PNG})
	} else if idDIB != 0 {
		s.queue = append(s.queue, richFormat{idDIB, safe.DIB})
	}
	return cr.richNext()
}
func (cr *cliprdr) richNext() error {
	s := &cr.incoming
	if s.pending || len(s.queue) == 0 {
		return nil
	}
	s.active = s.queue[0]
	s.queue = s.queue[1:]
	s.pending = true
	s.stale = false
	return cr.send(cbFormatDataRequest, 0, binary.LittleEndian.AppendUint32(nil, s.active.id))
}
func (cr *cliprdr) richDataResponse(body []byte, flags uint16) error {
	s := &cr.incoming
	if !s.pending {
		return nil
	}
	s.pending = false
	if s.stale {
		s.stale = false
		return cr.richNext()
	}
	if flags&cbResponseOK == 0 || len(body) > maxClipboardTextBytes {
		s.queue = nil
		s.content = desktop.ClipboardContent{}
		return nil
	}
	if s.active.kind == 0 {
		if len(body)%2 != 0 {
			s.queue = nil
			return nil
		}
		s.content.Text = utf16String(body)
	} else if s.active.kind == richFileManifest {
		files, err := safe.DecodeFileList(body)
		if err != nil {
			s.queue = nil
			s.content = desktop.ClipboardContent{}
			return nil
		}
		if cr.files != nil {
			_ = cr.files.PublishRemote(files)
		}
	} else {
		content, err := safe.DecodeImage(s.active.kind, body)
		if err != nil {
			s.queue = nil
			s.content = desktop.ClipboardContent{}
			return nil
		}
		s.content.PNG = content.PNG
	}
	if len(s.queue) > 0 {
		return cr.richNext()
	}
	if s.content.Text == "" && len(s.content.PNG) == 0 {
		return nil
	}
	if s.content.Validate() != nil {
		return nil
	}
	seq, err := cr.rich.SetClipboardContent(s.content)
	if err == nil {
		cr.mu.Lock()
		cr.lastSeq = seq
		cr.mu.Unlock()
	}
	s.content = desktop.ClipboardContent{}
	return nil
}
func (cr *cliprdr) richDataRequest(body []byte) error {
	if len(body) != 4 {
		return cr.send(cbFormatDataResponse, cbResponseFail, nil)
	}
	id := binary.LittleEndian.Uint32(body)
	cr.mu.Lock()
	content := cr.offered
	cr.mu.Unlock()
	var data []byte
	switch id {
	case richFileID:
		cr.mu.Lock()
		files := cr.offeredFiles
		seq := cr.offeredFileSeq
		cr.mu.Unlock()
		data, _ = safe.EncodeFileList(files)
		if len(data) > 0 {
			cr.mu.Lock()
			if cr.offeredFileSeq == seq {
				cr.fileManifestServed = true
			}
			cr.mu.Unlock()
		}
	case cfUnicodeText:
		if content.Text != "" {
			data = encodeUTF16Z(content.Text)
		}
	case richPNGID:
		if !cr.richImage {
			return cr.send(cbFormatDataResponse, cbResponseFail, nil)
		}
		if img, err := safe.DecodeImage(safe.PNG, content.PNG); err == nil {
			data = img.PNG
		}
	case wire.CfDib:
		if !cr.richImage {
			return cr.send(cbFormatDataResponse, cbResponseFail, nil)
		}
		if img, err := safe.DecodeImage(safe.PNG, content.PNG); err == nil {
			if decoded, e := png.Decode(bytes.NewReader(img.PNG)); e == nil && int64(decoded.Bounds().Dx())*int64(decoded.Bounds().Dy())*4+124 <= safe.MaxPDUBodyBytes {
				data = wire.EncodeDIB(decoded)
			}
		}
	}
	if len(data) == 0 || len(data) > maxClipboardTextBytes {
		return cr.send(cbFormatDataResponse, cbResponseFail, nil)
	}
	return cr.send(cbFormatDataResponse, cbResponseOK, data)
}
func (cr *cliprdr) announceRich(long bool) error {
	content := cr.rich.ClipboardContent()
	cr.mu.Lock()
	cr.offered = content
	cr.mu.Unlock()
	var formats []wire.Format
	if content.Text != "" {
		formats = append(formats, wire.Format{ID: cfUnicodeText})
	}
	if cr.richImage && len(content.PNG) > 0 {
		if cfg, e := png.DecodeConfig(bytes.NewReader(content.PNG)); e == nil && int64(cfg.Width)*int64(cfg.Height) <= safe.MaxImagePixels {
			formats = append(formats, wire.Format{ID: richPNGID, Name: wire.FormatPNG}, wire.Format{ID: wire.CfDib})
		}
	}
	cr.mu.Lock()
	filePeer := cr.filePeer
	cr.mu.Unlock()
	if cr.files != nil && filePeer {
		seq, files := cr.files.LocalOffer()
		cr.mu.Lock()
		if cr.offeredFileSeq != seq {
			cr.fileManifestServed = false
			cr.offeredFileSeq = seq
		}
		cr.offeredFiles = files
		cr.mu.Unlock()
		if len(files) > 0 {
			formats = append(formats, wire.Format{ID: richFileID, Name: wire.FormatFileGroup}, wire.Format{ID: richFileContentsID, Name: wire.FormatFileContents})
		}
	}
	return cr.sendRaw(wire.BuildFormats(formats, long))
}
