package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/VaalaCat/go-desktop/internal/hostwake"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

const MaxExtensionMetadata = 128 << 10

var ErrExtensionPending = errors.New("session host: no completed extension result")
var ErrExtensionBusy = errors.New("session host: extension request already pending")

type ExtensionResult struct{ Metadata, Data []byte }

// Extension requests are explicitly opted in at construction. This bounded
// asynchronous method owns at most one request/result, allowing JS/WASI hosts
// to keep pumping the same transport while a file or semantic RPC is in flight.
// JSON integer generations and offsets are decimal strings (lossless in JS).
type ExtensionRequest struct {
	Operation  string                `json:"operation"`
	Sequence   uint64                `json:"sequence,string,omitempty"`
	Generation uint64                `json:"generation,string,omitempty"`
	Index      uint32                `json:"index,omitempty"`
	Offset     uint64                `json:"offset,string,omitempty"`
	Length     uint32                `json:"length,omitempty"`
	Files      []native.FileEntry    `json:"files,omitempty"`
	Ref        native.SemanticRef    `json:"ref,omitempty"`
	Action     native.SemanticAction `json:"action,omitempty"`
	VirtualID  string                `json:"virtualID,omitempty"`
	Enabled    *bool                 `json:"enabled,omitempty"`
}

func (s *Session) ExtensionFeatures() native.Features {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready || s.client == nil {
		return 0
	}
	return s.client.Features() & (native.FeatureFileClipboard | native.FeatureSemantic | native.FeatureSemanticActions | native.FeatureVirtualOutputs | native.FeatureVirtualOutputManagement | native.FeatureTouch | native.FeaturePen)
}

func (s *Session) BeginExtensionJSON(metadata, data []byte) error {
	if len(metadata) == 0 || len(metadata) > native.MaxControlBytes || len(data) > native.MaxFileChunk {
		return native.ErrProtocol
	}
	var q ExtensionRequest
	d := json.NewDecoder(bytes.NewReader(metadata))
	d.DisallowUnknownFields()
	if e := d.Decode(&q); e != nil {
		return native.ErrProtocol
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return native.ErrProtocol
	}
	return s.BeginExtension(q, data)
}
func (s *Session) BeginExtension(q ExtensionRequest, data []byte) error {
	var feature native.Features
	switch q.Operation {
	case "file-offer", "file-read", "file-begin", "file-write", "file-finish", "file-abort":
		feature = native.FeatureFileClipboard
	case "semantic-snapshot":
		feature = native.FeatureSemantic
	case "semantic-action":
		feature = native.FeatureSemanticActions
	case "virtual-outputs":
		feature = native.FeatureVirtualOutputs
	case "virtual-output-set":
		feature = native.FeatureVirtualOutputManagement
	case "digitizer":
		feature = native.FeatureTouch | native.FeaturePen
		if q.Sequence == 0 {
			return native.ErrProtocol
		}
	default:
		return native.ErrProtocol
	}
	if q.Operation == "virtual-output-set" && (q.VirtualID == "" || q.Enabled == nil) {
		return native.ErrProtocol
	}
	if q.Enabled != nil {
		v := *q.Enabled
		q.Enabled = &v
	}
	if len(q.Files) > native.MaxClipboardFiles || len(q.Ref) > 256 || len(q.VirtualID) > 1024 || len(q.Action.Text) > native.MaxControlBytes || len(q.Action.Name) > 1024 {
		return native.ErrProtocol
	}
	for _, f := range q.Files {
		if len(f.Name) > native.MaxFileNameBytes {
			return native.ErrProtocol
		}
	}
	if len(data) > native.MaxFileChunk || len(data) > 0 && q.Operation != "file-write" || q.Operation == "file-write" && len(data) == 0 {
		return native.ErrProtocol
	}
	s.mu.Lock()
	if s.status != Ready || s.client == nil {
		s.mu.Unlock()
		return ErrClosed
	}
	if q.Operation == "digitizer" {
		feature &= s.client.Features()
		if feature == 0 {
			s.mu.Unlock()
			return native.ErrUnsupported
		}
	}
	if !s.client.Features().Has(feature) {
		s.mu.Unlock()
		return native.ErrUnsupported
	}
	if s.extensionPending || s.extensionResult != nil {
		s.mu.Unlock()
		return ErrExtensionBusy
	}
	c := s.client
	s.extensionPending = true
	s.mu.Unlock()
	q.Files = append([]native.FileEntry(nil), q.Files...)
	payload := bytes.Clone(data)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		v, b, e := executeExtension(ctx, c, q, payload)
		var out struct {
			OK        bool   `json:"ok"`
			Value     any    `json:"value,omitempty"`
			Error     string `json:"error,omitempty"`
			ErrorCode string `json:"error_code,omitempty"`
		}
		out.OK = e == nil
		if e != nil {
			info := native.DescribeError(e)
			out.Error, out.ErrorCode = info.Message, info.Code
			if len(out.Error) > 1024 {
				out.Error = out.Error[:1024]
			}
		} else {
			out.Value = v
		}
		metadata, err := json.Marshal(out)
		if err != nil || len(metadata) > MaxExtensionMetadata || len(b) > native.MaxFileChunk {
			metadata = []byte(`{"ok":false,"error":"extension response limit","error_code":"failed"}`)
			b = nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.status == Ready && s.client == c {
			s.extensionPending = false
			s.extensionResult = &ExtensionResult{Metadata: metadata, Data: b}
			hostwake.Signal(s.change.Wake())
		}
	}()
	return nil
}

func executeExtension(ctx context.Context, c *native.Client, q ExtensionRequest, data []byte) (any, []byte, error) {
	switch q.Operation {
	case "digitizer":
		v, e := c.Digitizer(ctx, q.Sequence)
		return v, nil, e
	case "semantic-snapshot":
		t, e := c.SemanticSnapshot(ctx)
		return t, nil, e
	case "semantic-action":
		return nil, nil, c.PerformSemantic(ctx, q.Ref, q.Action)
	case "virtual-outputs":
		v, e := c.VirtualOutputs(ctx)
		return v, nil, e
	case "virtual-output-set":
		return nil, nil, c.SetVirtualOutputEnabled(ctx, q.VirtualID, *q.Enabled)
	default:
		return executeFileExtension(ctx, c, q, data)
	}
}

// TakeExtension transfers one completed result. A pending result cannot be
// replaced until consumed, so the host never loses a chunk or action receipt.
func (s *Session) TakeExtension() (ExtensionResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready {
		return ExtensionResult{}, ErrClosed
	}
	if s.extensionResult == nil {
		return ExtensionResult{}, ErrExtensionPending
	}
	r := *s.extensionResult
	s.extensionResult = nil
	return r, nil
}

// CopyExtension supports foreign memory callers; short buffers do not
// consume, and return both required lengths atomically.
func (s *Session) CopyExtension(metadata, data []byte) (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status != Ready {
		return 0, 0, ErrClosed
	}
	if s.extensionResult == nil {
		return 0, 0, ErrExtensionPending
	}
	r := s.extensionResult
	mn, dn := len(r.Metadata), len(r.Data)
	if len(metadata) < mn || len(data) < dn {
		return mn, dn, io.ErrShortBuffer
	}
	copy(metadata, r.Metadata)
	copy(data, r.Data)
	s.extensionResult = nil
	return mn, dn, nil
}

func (q ExtensionRequest) validateFileNumbers() error {
	if q.Offset > uint64(^uint64(0)>>1) || q.Length > native.MaxFileChunk || q.Index >= 64 {
		return fmt.Errorf("session host: invalid file range")
	}
	return nil
}

type fileOfferValue struct {
	Generation uint64             `json:"generation,string"`
	Files      []native.FileEntry `json:"files"`
}

func executeFileExtension(ctx context.Context, c *native.Client, q ExtensionRequest, data []byte) (any, []byte, error) {
	if e := q.validateFileNumbers(); e != nil {
		return nil, nil, e
	}
	switch q.Operation {
	case "file-offer":
		offer, e := c.FileOffer(ctx)
		return fileOfferValue{offer.Generation, offer.Files}, nil, e
	case "file-read":
		p, e := c.ReadFileChunk(ctx, q.Generation, int(q.Index), int64(q.Offset), int(q.Length))
		return nil, p, e
	case "file-begin":
		offer, e := c.BeginFileUpload(ctx, q.Files)
		return fileOfferValue{offer.Generation, offer.Files}, nil, e
	case "file-write":
		return nil, nil, c.WriteFileChunk(ctx, q.Generation, int(q.Index), int64(q.Offset), data)
	case "file-finish":
		return nil, nil, c.FinishFileUpload(ctx, q.Generation)
	case "file-abort":
		return nil, nil, c.AbortFileUpload(ctx, q.Generation)
	default:
		return nil, nil, native.ErrProtocol
	}
}

// VisualClientMode is independent of opt-in metadata/file features.
type VisualClientMode uint8

const (
	ExactClient VisualClientMode = iota
	VideoClient
	HybridClient
	RegionClient
)

func NewExtendedClient(capacity, max int, trusted bool, mode VisualClientMode, opt Options) (*Session, error) {
	if mode > RegionClient {
		return nil, native.ErrUnsupported
	}
	return newClient(capacity, max, trusted, opt, clientMode(mode))
}
