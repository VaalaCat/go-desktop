package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func TestServeOptions(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"protocol", []string{"--protocol=sftp"}, "--protocol must be"},
		{"no listeners", []string{"--http=", "--vnc-listen=", "--rdp-listen="}, "enable at least one listener"},
		{"RDP-only cannot serve a static page alone", []string{"--protocol=rdp", "--rdp-listen=", "--http=127.0.0.1:0"}, "enable at least one listener"},
		{"shared password too long", []string{"--password=123456789"}, "VNCAuth requires 1–8"},
		{"explicit VNC password invalid", []string{"--vnc-password=a\rb"}, "VNCAuth requires 1–8"},
		{"RFB Web-only password validation", []string{"--protocol=vnc", "--vnc-listen=", "--rdp-listen=", "--password=a\nb"}, "VNCAuth requires 1–8"},
		{"paired TLS", []string{"--tls-cert=only.pem"}, "--tls-cert and --tls-key"},
		{"missing NLA password", []string{"--rdp-security=nla", "--rdp-listen=127.0.0.1:0", "--http=", "--vnc-listen="}, "NLA requires"},
		{"float flag", []string{"--fps=not-a-number"}, "invalid value for --fps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := &writeBuffer{}, &strings.Builder{}
			err := Run(t.Context(), append([]string{"serve", "--synthetic"}, tc.args...), nil, stdout, stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "123456789") {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}

func TestServeBindingAndWeb(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Occupy the default ports; explicit custom ports must be strict.
	for _, addr := range []string{"0.0.0.0:6080", "0.0.0.0:5900", "0.0.0.0:3389"} {
		held, err := net.Listen("tcp4", addr)
		if err != nil {
			if !errors.Is(err, syscall.EADDRINUSE) && !errors.Is(err, syscall.Errno(10048)) {
				t.Fatal(err)
			}
			continue
		}
		defer held.Close()
	}
	t.Run("conflict on custom port is an error", func(t *testing.T) {
		held, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		err = Run(ctx, []string{"serve", "--synthetic", "--http=" + held.Addr().String(), "--vnc-listen=", "--rdp-listen="}, nil, &writeBuffer{}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "Web listener:") {
			t.Fatal("expected listen failure:", err)
		}
	})
	t.Run("default ports fall back and info uses actual ports", func(t *testing.T) {
		webDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("override fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stop := runServeForTest(t, ctx, "--web-dir", webDir, "--password=an RDP-only pass", "--vnc-password=12345678", "--username=operator", "--view-only")
		defer stop()
		web := strings.Fields(strings.Split(stdout, "\n")[1])[2]
		if strings.Contains(web, ":6080") || strings.Contains(stdout, "vnc://0.0.0.0:5900") || strings.Contains(stdout, "rdp://0.0.0.0:3389") {
			t.Fatal(stdout)
		}
		web = strings.Replace(web, "0.0.0.0", "127.0.0.1", 1)
		res, err := http.Get(web + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var info desktopInfo
		if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
			t.Fatal(err)
		}
		if !info.PasswordRequired || !info.ViewOnly || info.RDPUsername != "operator" || info.VNCPort <= 0 || info.VNCPort == 5900 || info.RDPPort <= 0 || info.RDPPort == 3389 {
			t.Fatalf("unexpected info: %+v", info)
		}
		if strings.Contains(stdout, "12345678") || strings.Contains(stdout, "an RDP-only pass") {
			t.Fatal("startup logged a password")
		}
		res, err = http.Get(web + "/")
		if err != nil {
			t.Fatal(err)
		}
		page, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if string(page) != "override fixture" {
			t.Fatalf("--web-dir returned %q", page)
		}

		for _, tc := range []struct {
			origin string
			want   int
		}{{"http://lan.example:6080", 101}, {"http://other.example:6080", 403}, {"https://lan.example:6080", 403}} {
			req, _ := http.NewRequestWithContext(ctx, "GET", web+"/vnc", nil)
			req.Host = "lan.example:6080"
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Version", "13")
			req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.want {
				t.Fatalf("Origin %q with Host %q: got %s", tc.origin, req.Host, res.Status)
			}
		}
	})
	t.Run("Web-only RFB alias exposes no TCP ports", func(t *testing.T) {
		stdout, stop := runServeForTest(t, ctx, "--protocol=rfb", "--vnc-listen=", "--http=127.0.0.1:0", "--password=long-ignored-password", "--vnc-password=")
		defer stop()
		web := strings.Fields(strings.Split(stdout, "\n")[1])[2]
		res, err := http.Get(web + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var info desktopInfo
		if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
			t.Fatal(err)
		}
		if info.WSPath != "/vnc" || info.PasswordRequired || info.VNCPort != 0 || info.RDPPort != 0 || info.RDPFingerprint != "" || info.RDPUsername != "" {
			t.Fatalf("unexpected info: %+v", info)
		}
		if !strings.Contains(stdout, "Auth: none") {
			t.Fatal("missing startup authentication warning")
		}
	})
}

// Exercise Exact and Tight JPEG clients against the configuration used by serve.
func TestServeTightJPEG(t *testing.T) {
	base, err := frame.New(512, 320, 0)
	if err != nil {
		t.Fatal(err)
	}
	next := base.Clone()
	for y := range base.Height {
		baseRow, colorRow := base.Row(y, 0, base.Width), next.Row(y, 0, next.Width)
		for x := range base.Width {
			off := x * 4
			baseRow[off+3] = 255
			colorRow[off], colorRow[off+1], colorRow[off+2], colorRow[off+3] = byte(x+y), byte(y*3+x/3), byte(x*2+y/3), 255
		}
	}
	for _, tc := range []struct {
		name      string
		quality   int
		wantExact bool
	}{{"exact", 0, true}, {"fast", 40, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			desktopSource, err := memory.New(base)
			if err != nil {
				t.Fatal(err)
			}
			defer desktopSource.Close()
			server := newDesktopVNCServer(desktopSource, "synthetic", "", true)
			serverConn, clientConn := net.Pipe()
			defer clientConn.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = server.ServeConn(ctx, serverConn)
			}()
			defer func() { cancel(); <-done }()
			client, err := rfb.Connect(ctx, clientConn, rfb.ClientConfig{AllowNone: true, PreferTight: true, JPEGQuality: tc.quality, DisableCopyRect: true})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.Request(base.Bounds(), false); err != nil {
				t.Fatal(err)
			}
			if _, err := client.ReadUpdate(); err != nil {
				t.Fatal(err)
			}
			if err := desktopSource.Publish(next); err != nil {
				t.Fatal(err)
			}
			if err := client.Request(next.Bounds(), true); err != nil {
				t.Fatal(err)
			}
			update, err := client.ReadUpdate()
			if err != nil {
				t.Fatal(err)
			}
			if exact := bytes.Equal(update.Buffer.Pix, next.Pix); exact != tc.wantExact {
				t.Fatalf("Tight update exact=%t; want %t at requested JPEG quality %d", exact, tc.wantExact, tc.quality)
			}
		})
	}
}

type serveSummary chan string

func (s serveSummary) Write(p []byte) (int, error) { s <- string(p); return len(p), nil }
func (s serveSummary) Close() error                { return nil }

func runServeForTest(t *testing.T, parent context.Context, args ...string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	stdout := make(serveSummary, 1)
	done := make(chan error, 1)
	go func() { done <- Run(ctx, append([]string{"serve", "--synthetic"}, args...), nil, stdout, io.Discard) }()
	stop := func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("serve did not shut down")
		}
	}
	select {
	case summary := <-stdout:
		return summary, stop
	case err := <-done:
		cancel()
		t.Fatalf("serve exited before starting: %v", err)
	case <-ctx.Done():
		cancel()
		t.Fatal("serve did not start")
	}
	return "", nil
}
