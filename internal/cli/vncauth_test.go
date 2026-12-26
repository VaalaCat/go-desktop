package cli

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

func testFlags(t *testing.T, args ...string) vncAuthFlags {
	t.Helper()
	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	a := addVNCAuthFlags(fs)
	if e := cliconfig.Parse(fs, args); e != nil {
		t.Fatal(e)
	}
	return a
}
func TestVNCCLIRemoteCredentials(t *testing.T) {
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	for _, addr := range []string{"192.0.2.1:5900", "ws://example.com:6080/vnc", "wss://example.com/vnc"} {
		if cfg, err := testFlags(t).client(addr); err != nil || !cfg.AllowNone {
			t.Fatal(addr, err)
		}
		if cfg, err := testFlags(t, "-password", "fixture").client(addr); err != nil || cfg.AllowNone || cfg.VNCPassword != "fixture" {
			t.Fatal(addr, err)
		}
	}
	t.Setenv(cliconfig.PasswordEnv, "xY6$k2z!")
	if err := testFlags(t).stdioServer(&rfb.ServerConfig{}); err == nil {
		t.Fatal("trusted stdio accepted credentials")
	}
	t.Setenv(cliconfig.PasswordEnv, "too-long-pass")
	if _, e := testFlags(t).password(); e == nil {
		t.Fatal("password silently truncated")
	}
	t.Setenv(cliconfig.PasswordEnv, "temporary")
	os.Unsetenv(cliconfig.PasswordEnv)
	path := filepath.Join(t.TempDir(), "password")
	if e := os.WriteFile(path, []byte("xY6$k2z!\r\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if p, e := testFlags(t, "-password-file", path).password(); e != nil || p != "xY6$k2z!" {
		t.Fatal(e)
	}
	if runtime.GOOS != "windows" {
		os.Chmod(path, 0644)
		if _, e := testFlags(t, "-password-file", path).password(); e == nil {
			t.Fatal("public-readable password file accepted")
		}
	}
}
func TestNativeVNCDefaultRightsAndViewOnly(t *testing.T) {
	for _, v := range []struct {
		name                              string
		stdio, none, view, resize         bool
		args                              []string
		wantInput, wantClipboard, wantErr bool
	}{
		{name: "authenticated-default", wantInput: true, wantClipboard: true},
		{name: "view-only", view: true},
		{name: "explicit input false", args: []string{"-allow-input=false"}, wantClipboard: true},
		{name: "explicit clipboard false", args: []string{"-allow-clipboard=false"}, wantInput: true},
		{name: "trusted-none loopback default", none: true, wantInput: true, wantClipboard: true},
		{name: "trusted-none explicit input", none: true, args: []string{"-allow-input"}, wantInput: true, wantClipboard: true},
		{name: "trusted-stdio compatibility", stdio: true},
		{name: "trusted-stdio explicit clipboard", stdio: true, args: []string{"-allow-clipboard"}, wantClipboard: true},
		{name: "view-only mutation conflict", view: true, resize: true, wantErr: true},
	} {
		t.Run(v.name, func(t *testing.T) {
			fs := flag.NewFlagSet("native", flag.ContinueOnError)
			input := fs.Bool("allow-input", !v.stdio, "")
			clip := fs.Bool("allow-clipboard", !v.stdio, "")
			if e := fs.Parse(v.args); e != nil {
				t.Fatal(e)
			}
			e := resolveNativeVNCRights(v.view, input, clip, v.resize, false)
			if (e != nil) != v.wantErr || (!v.wantErr && (*input != v.wantInput || *clip != v.wantClipboard)) {
				t.Fatalf("rights input=%t clipboard=%t err=%v", *input, *clip, e)
			}
		})
	}
}

func TestVNCTLSFlagsOnStdio(t *testing.T) {
	for _, args := range [][]string{nil, {"-tls-cert", "cert"}, {"-tls-key", "key"}, {"-tls-cert", "cert", "-tls-key", "key"}} {
		fs := flag.NewFlagSet("tls", flag.ContinueOnError)
		flags := addVNCTLSFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		if err := flags.validateStdio(); (err != nil) != (len(args) != 0) {
			t.Fatal(args, err)
		}
	}
}

func TestVNCShortPassword(t *testing.T) {
	if p, e := testFlags(t, "--password", "abc").password(); e != nil || p != "abc" {
		t.Fatal("valid short password rejected", e)
	}
}
