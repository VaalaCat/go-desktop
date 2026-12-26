package main

import (
	"archive/zip"
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/desktop"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func colorFixture(t *testing.T, color [4]byte) *frame.Buffer {
	t.Helper()
	f, e := frame.New(64, 64, 0)
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < len(f.Pix); i += 4 {
		copy(f.Pix[i:i+4], color[:])
	}
	return f
}
func TestAutomaticWireFixture(t *testing.T) {
	a := colorFixture(t, [4]byte{200, 20, 230, 255})
	b := colorFixture(t, [4]byte{65, 220, 15, 255})
	old := colorFixture(t, [4]byte{30, 30, 30, 255})
	// The real report already contained 911 magenta pixels before paint.
	// Keep 1024 incidental pixels so the old Count-only test would pass.
	copy(old.Pix[:1024*4], a.Pix[:1024*4])
	d, e := memory.New(old)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	srv := rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, ReadOnly: true})
	go srv.ServeConn(ctx, serverConn)
	c, e := rfb.Connect(ctx, clientConn, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	baseline, e := waitFixture(ctx, clientConn, c, func(f *frame.Buffer) bool { return f != nil })
	if e != nil {
		t.Fatal(e)
	}
	if checkpattern.Count(baseline, checkpattern.Magenta) != 1024 {
		t.Fatal("the prepaint fixture must contain incidental magenta")
	}
	go func() { time.Sleep(300 * time.Millisecond); _ = d.Publish(a) }()
	first, e := waitFixture(ctx, clientConn, c, func(f *frame.Buffer) bool {
		return checkpattern.Introduced(baseline, f, checkpattern.Magenta) >= checkpattern.MinimumPixels
	})
	if e != nil {
		t.Fatal(e)
	}
	go func() { time.Sleep(300 * time.Millisecond); _ = d.Publish(b) }()
	second, e := waitFixture(ctx, clientConn, c, func(f *frame.Buffer) bool {
		return checkpattern.IntroducedTransition(baseline, first, f, checkpattern.Magenta, checkpattern.Green) >= checkpattern.MinimumPixels
	})
	if e != nil {
		t.Fatal(e)
	}
	if n := checkpattern.IntroducedTransition(baseline, first, second, checkpattern.Magenta, checkpattern.Green); n != 3072 {
		t.Fatalf("expected exact transition, got %d", n)
	}
}
func TestReportArchiveOnlyKnownJSON(t *testing.T) {
	out := filepath.Join(t.TempDir(), "report")
	if e := os.MkdirAll(filepath.Join(out, "gpu-synthetic"), 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"report.json", "gpu-synthetic/report.json", "private-screen.png", "clipboard.txt", "gpu-synthetic/screen.png"} {
		if e := os.WriteFile(filepath.Join(out, name), []byte("{}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	path, e := archiveReports(out)
	if e != nil {
		t.Fatal(e)
	}
	z, e := zip.OpenReader(path)
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	if len(z.File) != 2 || z.File[0].Name != "report.json" || z.File[1].Name != "gpu-synthetic/report.json" {
		t.Fatalf("unexpected report archive: %v", z.File)
	}
}

// Existing display selection must not launch or call another SCK enumeration
// after Open. A virtual display is the only case requiring live identification.
type countingProvider struct{ caps, displays int }

func (p *countingProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	p.caps++
	return desktop.Capabilities{Capture: true}, nil
}
func (p *countingProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	p.displays++
	return []desktop.Display{{ID: "new-virtual"}}, nil
}
func (p *countingProvider) Open(context.Context, desktop.Spec) (desktop.Desktop, error) {
	return nil, errors.New("not part of active listing")
}
func TestMacPhysicalCaptureAvoidsLiveEnumeration(t *testing.T) {
	p := &countingProvider{}
	before := listing{Displays: []desktop.Display{{ID: "selected"}}}
	after, provenance, e := activeListingForOS(context.Background(), p, desktop.Spec{DisplayID: "selected"}, before, "darwin")
	if e != nil || p.caps != 0 || p.displays != 0 || !contains(after, "selected") || !strings.Contains(provenance, "preflight") {
		t.Fatalf("unexpected query: %+v, %+v, %q, %v", p, after, provenance, e)
	}
	after, _, e = activeListingForOS(context.Background(), p, desktop.Spec{Virtual: true}, before, "darwin")
	if e != nil || p.caps != 1 || p.displays != 1 || !contains(after, "new-virtual") {
		t.Fatalf("virtual listing wrong: %+v, %+v, %v", p, after, e)
	}
}

func TestGPUFailureSummaryKeepsStageAndNotRawStderr(t *testing.T) {
	var g gpuErrorProbe
	_, _ = g.Write([]byte("panic: runtime error: invalid memory address\nPRIVATE_PATH"))
	got := gpuFailureSummary("PASS earlier", "", "synthetic GPU region", errors.New("exit status 2"), g.kind())
	if !strings.Contains(got, "exit status 2") || !strings.Contains(got, "synthetic GPU region") || !strings.Contains(got, "nil-pointer panic") || strings.Contains(got, "PRIVATE_PATH") {
		t.Fatal(got)
	}
}

func TestGPUOnlyNoScreenOrInput(t *testing.T) {
	var r report
	calls := 0
	runGPUOnly(context.Background(), "fixture", &r, func(_ context.Context, out, name string, args []string) string {
		calls++
		if name != "gpu-synthetic" || out != "fixture" || len(args) != 0 {
			t.Fatal(name, args)
		}
		return "PASS synthetic"
	}, func(_ context.Context, out string) (string, string) {
		calls++
		return "PASS CPU", "FAIL native fixture"
	})
	if calls != 2 || r.Mode != "synthetic GPU only" || r.Automatic.NativeMultiCodec != "FAIL native fixture" || r.Automatic.NativeVideo != "not run: GPU-only" || r.NativeInput != "not run: GPU-only" || r.Before.Caps.Capture {
		t.Fatal(r)
	}
}
