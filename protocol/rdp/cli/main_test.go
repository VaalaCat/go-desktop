package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rdp/server"
)

const fixturePassword = "fixture-secret-123456"

func TestCredentialAuthorization(t *testing.T) {
	o := options{user: "demo", domain: "local"}
	a := credentialAuthorizer(o.user, o.domain, sha256.Sum256([]byte(fixturePassword)))
	for _, tt := range []struct {
		user, domain, pass string
		ok                 bool
	}{
		{"demo", "local", fixturePassword, true},
		{"demo", "local", "wrong-password", false},
		{"other", "local", fixturePassword, false},
		{"demo", "", fixturePassword, false},
	} {
		err := a(context.Background(), &server.ConnInfo{User: tt.user, Domain: tt.domain, Password: tt.pass})
		if (err == nil) != tt.ok {
			t.Fatal("credential policy mismatch")
		}
	}
}

func TestCertNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	args := []string{"cert", "-tls-cert", cert, "-tls-key", key, "-host", "127.0.0.1"}
	if err := Run(context.Background(), args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := tls.LoadX509KeyPair(cert, key); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), args, io.Discard, io.Discard); err == nil {
		t.Fatal("overwrote identity")
	}
	after, err := os.ReadFile(key)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("private key changed")
	}
}

type testServer struct {
	addr, pin string
	cancel    context.CancelFunc
	done      chan error
}

func launch(t *testing.T, extra ...string) *testServer {
	t.Helper()
	t.Setenv(cliconfig.PasswordEnv, fixturePassword)
	return launchWith(t, true, extra...)
}
func launchWith(t *testing.T, provided bool, extra ...string) *testServer {
	t.Helper()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := Run(context.Background(), []string{"cert", "-tls-cert", cert, "-tls-key", key}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		args := []string{"-listen", "127.0.0.1:0", "-synthetic"}
		if provided {
			args = append(args, "-tls-cert", cert, "-tls-key", key, "-username", "demo")
		}
		err := Run(ctx, append(args, extra...), pw, io.Discard)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		pr.Close()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("server shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("server shutdown stalled")
		}
	})
	scan := bufio.NewScanner(pr)
	var lines []string
	for i := 0; i < 3; i++ {
		if !scan.Scan() {
			t.Fatalf("server not ready: %v", scan.Err())
		}
		lines = append(lines, scan.Text())
	}
	if !strings.HasPrefix(lines[0], "RDP listening: ") || !strings.HasPrefix(lines[1], "Certificate SHA256: ") {
		t.Fatal("bad startup")
	}
	return &testServer{addr: strings.TrimPrefix(lines[0], "RDP listening: "), pin: strings.TrimPrefix(lines[1], "Certificate SHA256: "), cancel: cancel, done: done}
}

func (s *testServer) connect(ctx context.Context, user, pass, pin string) (*client.Client, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, err
	}
	return client.Connect(ctx, conn, client.ClientConfig{Username: user, Password: pass, CertificateFingerprint: pin, Width: 640, Height: 360, Timeout: 3 * time.Second})
}
func TestCommandRealTCPAuthenticatedFrame(t *testing.T) {
	s := launch(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c, err := s.connect(ctx, "demo", fixturePassword, s.pin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for ctx.Err() == nil {
		f, err := c.ReadFrame(200 * time.Millisecond)
		if errors.Is(err, client.ErrNoUpdate) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Buffer == nil || f.Buffer.Width != 640 || f.Buffer.Height != 360 {
			t.Fatal("wrong framebuffer")
		}
		got := f.Buffer.Row(100, 100, 1)
		if !bytes.Equal(got, []byte{192, 120, 30, 255}) {
			t.Fatalf("unexpected frame color %v", got)
		}
		return
	}
	t.Fatal("no frame")
}
func TestCommandTCPRejectsWrongPassword(t *testing.T) {
	s := launch(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c, err := s.connect(ctx, "demo", "wrong-password-123", s.pin)
	if c != nil {
		c.Close()
	}
	if err == nil {
		t.Fatal("wrong password admitted")
	}
	// Fresh server, correct pin: this is actual TLS + RDP admission failure.
	t.Log("incorrect credentials rejected during RDP setup")
}
func TestCommandRejectsWrongPin(t *testing.T) {
	s := launch(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c, err := s.connect(ctx, "demo", fixturePassword, strings.Repeat("00", 32))
	if c != nil {
		c.Close()
	}
	if err == nil {
		t.Fatal("wrong TLS pin admitted")
	}
}

func TestCommandHandshakeDeadlineReleasesSlot(t *testing.T) {
	s := launch(t, "-handshake-timeout", "1s")
	raw, err := net.DialTimeout("tcp", s.addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetReadDeadline(time.Now().Add(3 * time.Second))
	var b [1]byte
	if _, err := raw.Read(b[:]); err == nil {
		t.Fatal("unauthenticated connection not closed")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("server handshake timeout failed", err)
	}
	// Slot should now be reusable. The server may still unwind its former
	// connection goroutine; retry only that transient admission window.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		c, err := s.connect(ctx, "demo", fixturePassword, s.pin)
		if err == nil {
			c.Close()
			return
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	t.Fatal("slot not restored after unauthenticated timeout")
}
func TestSecretFilePolicy(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte(fixturePassword+"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := passwordDigest(file, "")
	if err != nil || got != sha256.Sum256([]byte(fixturePassword)) {
		t.Fatal("file secret invalid", err)
	}
	t.Setenv(cliconfig.PasswordEnv, fixturePassword)
	if _, err := passwordDigest(file, fixturePassword); err == nil {
		t.Fatal("ambiguous credential sources accepted")
	}
}

func TestCommandUnauthenticatedLoopbackEphemeralTLS(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	s := launchWith(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c, err := s.connect(ctx, "", "", s.pin)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for ctx.Err() == nil {
		f, err := c.ReadFrame(200 * time.Millisecond)
		if errors.Is(err, client.ErrNoUpdate) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Buffer == nil || f.Buffer.Width != 640 || f.Buffer.Height != 360 {
			t.Fatal("wrong framebuffer")
		}
		return
	}
	t.Fatal("no frame")
}
func TestRemoteCanUseEphemeralTLSWithoutPassword(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	for _, addr := range []string{"192.0.2.1:3389", "0.0.0.0:0", "[::]:0"} {
		o, err := parse([]string{"-listen", addr, "-synthetic"}, io.Discard)
		if err != nil || o.requirePassword || o.cert != "" {
			t.Fatal(addr, o, err)
		}
	}
}
func TestNativeDefaultControlViewOnly(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	o, err := parse(nil, io.Discard)
	if err != nil || !o.input || o.synthetic || o.noClipboard {
		t.Fatal("native default should enable input and clipboard", err)
	}
	o, err = parse([]string{"-view-only"}, io.Discard)
	if err != nil || o.input {
		t.Fatal("view-only failed", err)
	}
	o, err = parse([]string{"-synthetic"}, io.Discard)
	if err != nil || o.input {
		t.Fatal("synthetic input enabled", err)
	}
}

func TestCommandRealTCPNLA(t *testing.T) {
	s := launch(t, "-security", "nla")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, conn, client.ClientConfig{Username: "demo", Password: fixturePassword, CertificateFingerprint: s.pin, Width: 640, Height: 360, Timeout: 5 * time.Second, RequireNLA: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.NLA() {
		t.Fatal("not NLA")
	}
	for ctx.Err() == nil {
		f, err := c.ReadFrame(200 * time.Millisecond)
		if errors.Is(err, client.ErrNoUpdate) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Buffer == nil || f.Buffer.Width != 640 || f.Buffer.Height != 360 {
			t.Fatal("wrong framebuffer")
		}
		return
	}
	t.Fatal("no frame")
}

func TestCommandNLAWrongPassword(t *testing.T) {
	s := launch(t, "-security", "nla")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, conn, client.ClientConfig{Username: "demo", Password: "wrong-password-123", CertificateFingerprint: s.pin, RequireNLA: true, Timeout: 3 * time.Second})
	if c != nil {
		c.Close()
	}
	if err == nil {
		t.Fatal("incorrect NLA password admitted")
	}
	t.Log(err)
}

func TestClientNLARequireRejectTLS(t *testing.T) {
	s := launch(t, "-security", "tls")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, conn, client.ClientConfig{Username: "demo", Password: fixturePassword, CertificateFingerprint: s.pin, RequireNLA: true, Timeout: 3 * time.Second})
	if c != nil {
		c.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "NLA required") {
		t.Fatal("TLS downgrade accepted", err)
	}
}

func TestCommandRealTCPNLASPNEGO(t *testing.T) {
	s := launch(t, "-security", "nla")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, conn, client.ClientConfig{Username: "demo", Password: fixturePassword, CertificateFingerprint: s.pin, Width: 640, Height: 360, Timeout: 5 * time.Second, RequireNLA: true, SPNEGO: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.NLA() {
		t.Fatal("not NLA")
	}
	for ctx.Err() == nil {
		f, err := c.ReadFrame(200 * time.Millisecond)
		if errors.Is(err, client.ErrNoUpdate) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if f.Buffer == nil || f.Buffer.Width != 640 || f.Buffer.Height != 360 {
			t.Fatal("wrong framebuffer")
		}
		return
	}
	t.Fatal("no frame")
}

func TestCommandNLAPinReject(t *testing.T) {
	s := launch(t, "-security", "nla")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.Connect(ctx, conn, client.ClientConfig{Username: "demo", Password: fixturePassword, CertificateFingerprint: strings.Repeat("00", 32), RequireNLA: true, Timeout: 3 * time.Second})
	if c != nil {
		c.Close()
	}
	if err == nil {
		t.Fatal("wrong TLS fingerprint accepted")
	}
}

func TestServerNLARejectsTLSOnlyNegotiation(t *testing.T) {
	s := launch(t, "-security", "nla")
	conn, err := net.DialTimeout("tcp", s.addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	// TPKT + X.224 CR TPDU + RDP_NEG_REQ protocolSSL only.
	req := []byte{3, 0, 0, 19, 14, 0xe0, 0, 0, 0, 0, 0, 1, 0, 8, 0, 1, 0, 0, 0}
	if _, err = conn.Write(req); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 19)
	if _, err = io.ReadFull(conn, reply); err != nil {
		t.Fatal(err)
	}
	if reply[11] != 3 || reply[15] != 5 || reply[16] != 0 || reply[17] != 0 || reply[18] != 0 {
		t.Fatalf("TLS-only downgrade not refused with HYBRID_REQUIRED: %x", reply)
	}
}

func TestConfiguredPasswordSources(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "env-secret")
	file := filepath.Join(t.TempDir(), "options.json")
	if err := os.WriteFile(file, []byte(`{"protocol":"rdp","password":"file-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// The weak fixture is intentional: no replacement SDK policy on host values.
	// The server still validates it against the exact configured application credential.
	s := launchWith(t, true, "--config", file, "--password", "cli-pass")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c, err := s.connect(ctx, "demo", "cli-pass", s.pin)
	if err != nil {
		t.Fatal("CLI credential rejected", err)
	}
	c.Close()
	// Existing wrong-password connection suite checks actual protocol rejection;
	// also assert the effective credential is not the lower precedence source.
	o, err := parse([]string{"--config", file}, io.Discard)
	if err != nil || o.plaintext != "env-secret" {
		t.Fatal("environment precedence", err)
	}
}

func TestCommandFixedViewportTCP(t *testing.T) {
	s := launch(t, "-output-width", "320", "-output-height", "240")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c, e := s.connect(ctx, "demo", fixturePassword, s.pin)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	for ctx.Err() == nil {
		f, e := c.ReadFrame(200 * time.Millisecond)
		if errors.Is(e, client.ErrNoUpdate) {
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		if f.Buffer.Width != 320 || f.Buffer.Height != 240 {
			t.Fatal(f.Buffer.Bounds())
		}
		if !bytes.Equal(f.Buffer.Row(0, 160, 1), []byte{0, 0, 0, 255}) || !bytes.Equal(f.Buffer.Row(80, 80, 1), []byte{192, 120, 30, 255}) {
			t.Fatal("incorrect letterboxed RDP pixels")
		}
		return
	}
	t.Fatal("no frame")
}
