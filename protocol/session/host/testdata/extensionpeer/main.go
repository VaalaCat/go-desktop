// Real Session stdio peer with entirely caller-owned in-memory fixtures.
// No native desktop, system clipboard, files on disk, or UI are accessed.
package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"os"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

var download = []byte("P25 remote clipboard\x00\xff")
var upload = []byte("P25 client upload\x00\xfe")

type sink struct{ b []byte }

func (s *sink) WriteFileChunk(_ context.Context, index int, offset int64, p []byte) error {
	if index != 0 || offset != int64(len(s.b)) {
		return fmt.Errorf("fixture range")
	}
	s.b = append(s.b, p...)
	return nil
}
func (s *sink) Commit(context.Context) error {
	if !bytes.Equal(s.b, upload) {
		return fmt.Errorf("fixture mismatch")
	}
	fmt.Fprintln(os.Stderr, "UPLOAD PASS: exact fixture bytes")
	return nil
}
func (s *sink) Abort() { s.b = nil }

type semantic struct{}

func (semantic) Snapshot(context.Context) (session.SemanticTree, error) {
	now := time.Now()
	return session.SemanticTree{ObservedFrom: now, ObservedUntil: now, ExpiresAt: now.Add(10 * time.Second),
		Coordinates: session.SemanticUIAScreen, Root: "local-root", Nodes: []session.SemanticNode{
			{Ref: "local-root", Role: "window", Name: "private title", State: session.SemanticState{Visible: true, Showing: true, Enabled: true}, Bounds: &session.SemanticBounds{X: 0, Y: 0, Width: 64, Height: 48}, ChildCount: 2},
			{Ref: "local-button", Parent: "local-root", Role: "button", Name: "private button", State: session.SemanticState{Visible: true, Showing: true, Enabled: true}, Bounds: &session.SemanticBounds{X: 8, Y: 8, Width: 20, Height: 16}, Actions: []session.SemanticActionDescriptor{{Kind: session.SemanticInvoke, Name: "press"}}},
			{Ref: "local-protected", Parent: "local-root", Role: "password", Name: "never disclose", State: session.SemanticState{Visible: true, Showing: true, Protected: true, Editable: true}, Bounds: &session.SemanticBounds{X: 32, Y: 8, Width: 20, Height: 16}},
		}}, nil
}
func (semantic) Perform(_ context.Context, ref session.SemanticRef, a session.SemanticAction) error {
	if ref != "local-button" || a.Kind != session.SemanticInvoke || a.Name != "press" {
		return fmt.Errorf("fixture rejected")
	}
	fmt.Fprintln(os.Stderr, "SEMANTIC PASS: scoped action invoked")
	return nil
}

type virtualManager struct {
	mu      sync.Mutex
	enabled bool
}

func (m *virtualManager) VirtualOutputs(context.Context) ([]desktop.VirtualOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := desktop.VirtualOutput{ID: "fixture-output", Name: "Fixture output", Enabled: m.enabled}
	if m.enabled {
		v.CaptureDisplayID = "fixture-display"
	}
	return []desktop.VirtualOutput{v}, nil
}
func (m *virtualManager) SetVirtualOutputEnabled(_ context.Context, id string, enable bool) error {
	if id != "fixture-output" {
		return desktop.ErrDisplayModeUnavailable
	}
	m.mu.Lock()
	m.enabled = enable
	m.mu.Unlock()
	fmt.Fprintln(os.Stderr, "VIRTUAL PASS: fixture topology changed")
	return nil
}

type displays struct{ *memory.Desktop }

func (d displays) Resize(_ context.Context, size image.Point) error {
	if size != image.Pt(80, 50) {
		return desktop.ErrUnsupportedDisplayMode
	}
	b, err := frame.New(size.X, size.Y, 0)
	if err != nil {
		return err
	}
	return d.PublishOwned(b)
}

func (displays) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "fixture-display", Name: "Fixture display"}}, nil
}
func (displays) DisplayModes(context.Context, string) ([]desktop.DisplayMode, error) {
	return []desktop.DisplayMode{{ID: "fixture-mode", PixelSize: image.Pt(64, 48), Current: true}}, nil
}
func (displays) SetDisplayMode(context.Context, string, string) error { return nil }
func (displays) Switch(context.Context, desktop.Spec) error           { return nil }

func main() {
	b, _ := frame.New(64, 48, 0)
	for i := 3; i < len(b.Pix); i += 4 {
		b.Pix[i] = 255
	}
	d, e := memory.New(b)
	if e != nil {
		panic(e)
	}
	defer d.Close()
	files := session.NewFileClipboard(session.FileClipboardOptions{AllowDownload: true, AcceptUpload: func(_ context.Context, o session.FileOffer) (session.FileSink, error) {
		if len(o.Files) != 1 || o.Files[0].Name != "upload.bin" || o.Files[0].Size != int64(len(upload)) {
			return nil, session.ErrFileUnauthorized
		}
		return &sink{}, nil
	}})
	if _, e = files.Publish([]session.FileSource{{Entry: session.FileEntry{Name: "下载.bin", Size: int64(len(download))}, Reader: bytes.NewReader(download)}}); e != nil {
		panic(e)
	}
	sem, e := session.NewSemanticEndpoint(semantic{}, session.SemanticOptions{AllowInspection: true, AllowActions: []session.SemanticActionDescriptor{{Kind: session.SemanticInvoke, Name: "press"}}})
	if e != nil {
		panic(e)
	}
	con, e := stdio.New(os.Stdin, os.Stdout)
	if e != nil {
		panic(e)
	}
	source := displays{d}
	if e = session.NewServer(source, session.ServerConfig{TrustedStream: true, AllowResize: true, Displays: source, AllowDisplayManagement: true, Files: files, Semantic: sem, VirtualOutputs: &virtualManager{}, AllowVirtualOutputManagement: true, MaxPayload: 4 << 20}).ServeConn(context.Background(), con); e != nil {
		fmt.Fprintln(os.Stderr, e)
	}
}
