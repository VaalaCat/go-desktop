package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/stdio"
)

type writeBuffer struct{ bytes.Buffer }

func (*writeBuffer) Close() error { return nil }

func TestRun(t *testing.T) {
	before := slices.Clone(os.Args)
	defer func() {
		if !slices.Equal(before, os.Args) {
			t.Fatal("Run changed os.Args")
		}
	}()
	for _, tc := range []struct {
		name           string
		args           []string
		stdout, stderr string
		wantErr        bool
	}{
		{"help", []string{"--help"}, "capture-stdio", "", false},
		{"bad flag", []string{"serve-stdio", "-invalid"}, "", "flag provided but not defined", true},
		{"core help", []string{"serve-stdio", "-h"}, "", "-width", true},
		{"serve help", []string{"serve", "--protocol=rdp", "--help"}, "--synthetic", "", false},
		{"RDP cert help", []string{"rdp-cert", "-h"}, "", "-host", false},
		{"bad route", []string{"serve", "-protocol"}, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := &writeBuffer{}, &bytes.Buffer{}
			args := slices.Clone(tc.args)
			err := Run(t.Context(), args, io.NopCloser(strings.NewReader("")), stdout, stderr)
			if (err != nil) != tc.wantErr || tc.name == "core help" && !errors.Is(err, flag.ErrHelp) {
				t.Fatal(err)
			}
			check := func(got, want string) bool {
				if want == "" {
					return got == ""
				}
				return strings.Contains(got, want)
			}
			if !check(stdout.String(), tc.stdout) || !check(stderr.String(), tc.stderr) || !slices.Equal(args, tc.args) {
				t.Fatalf("stdout=%q stderr=%q args=%q", stdout, stderr, args)
			}
		})
	}
	t.Run("serve-stdio uses caller's duplex pipes", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		serverIn, clientOut := io.Pipe()
		clientIn, serverOut := io.Pipe()
		conn, err := stdio.New(clientIn, clientOut)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var diagnostics bytes.Buffer
		done := make(chan error, 1)
		go func() {
			done <- Run(ctx, []string{"serve-stdio", "-protocol", "session", "-width", "64", "-height", "48", "-fps", "0"}, serverIn, serverOut, &diagnostics)
		}()
		peer, err := session.Connect(ctx, conn, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames})
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close()
		f, err := peer.NextFrame(ctx)
		if err != nil || f.Buffer.Bounds().Size() != image.Pt(64, 48) {
			t.Fatal("invalid first frame", err)
		}
		peer.Close()
		if err := <-done; err != nil || !strings.Contains(diagnostics.String(), "trusted caller-owned stdio") {
			t.Fatal(err, diagnostics.String())
		}
	})
	t.Run("capture-stdio preserves child flags and routes diagnostics", func(t *testing.T) {
		t.Setenv("GO_DESKTOP_CLI_TEST_PEER", "1")
		out := filepath.Join(t.TempDir(), "frame.png")
		args := []string{"capture-stdio", "-protocol", "session", "-out", out, "--", os.Args[0], "-test.run=^TestCapturePeer$", "--", "-protocol", "session"}
		stdout, stderr := &writeBuffer{}, &bytes.Buffer{}
		if err := Run(t.Context(), args, nil, stdout, stderr); err != nil {
			t.Fatal(err, stderr.String())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "trusted caller-owned stdio") {
			t.Fatal(stdout.String(), stderr.String())
		}
		f, err := os.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := png.DecodeConfig(f)
		if err != nil || img.Width != 64 || img.Height != 48 {
			t.Fatal(img, err)
		}
	})
}

func TestCapturePeer(t *testing.T) {
	if os.Getenv("GO_DESKTOP_CLI_TEST_PEER") != "1" {
		return
	}
	at := slices.Index(os.Args, "--")
	if at < 0 || !slices.Equal(os.Args[at+1:], []string{"-protocol", "session"}) {
		fmt.Fprintln(os.Stderr, "missing child flags")
		os.Exit(1)
	}
	args := append([]string{"serve-stdio", "-fps", "0", "-width", "64", "-height", "48"}, os.Args[at+1:]...)
	if err := Run(t.Context(), args, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestCaptureStdioCancelWithInheritedStderr(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires a POSIX shell")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	done := make(chan error, 1)
	var stderr bytes.Buffer
	go func() {
		done <- Run(ctx, []string{"capture-stdio", "-protocol", "session", "--", sh, "-c", `sleep 30 </dev/null >/dev/null & printf '%s\n' "$!" > "$1"; exec sleep 30`, "fixture", pidFile}, nil, &writeBuffer{}, &stderr)
	}()
	deadline := time.After(5 * time.Second)
	for {
		data, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			process, err := os.FindProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			defer process.Kill()
			break
		}
		select {
		case err := <-done:
			t.Fatalf("capture ended before the descendant started: %v", err)
		case <-deadline:
			t.Fatal("descendant did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled capture returned success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("capture waited for the descendant holding stderr open")
	}
}
