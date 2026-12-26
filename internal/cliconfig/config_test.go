package cliconfig

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func file(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cfg.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrecedenceAndCredentialAlternatives(t *testing.T) {
	path := file(t, `{"listen":"127.0.0.1:1111","password-file":"file.txt","fps":10,"allow-input":true,"tls-cert":"a.pem"}`)
	t.Setenv("GO_DESKTOP_LISTEN", "127.0.0.1:2222")
	t.Setenv("GO_DESKTOP_PASSWORD", "environment")
	t.Setenv("GO_DESKTOP_FPS", "20")
	t.Setenv("GO_DESKTOP_ALLOW_INPUT", "false")
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:0", "listen")
	password := fs.String("password", "", "password")
	passwordFile := fs.String("password-file", "", "password file")
	fps := fs.Int("fps", 5, "fps")
	input := fs.Bool("allow-input", false, "input")
	cert := fs.String("tls-cert", "", "tls cert")
	err := Parse(fs, []string{"--config", path, "--listen=127.0.0.1:3333", "--password-file=cli.txt", "--fps=30"})
	if err != nil || *listen != "127.0.0.1:3333" || *password != "" || *passwordFile != "cli.txt" || *fps != 30 || *input || *cert != "a.pem" {
		t.Fatal("precedence failed", err)
	}
}

func TestRejectsConflictsUnknownAndSecretDiagnostics(t *testing.T) {
	const secret = "DoNotEcho123"
	for _, tc := range []struct {
		name, body string
		args       []string
	}{
		{"unknown", `{"typo":"` + secret + `"}`, nil},
		{"duplicate", `{"password":"` + secret + `","password":"other"}`, nil},
		{"null", `{"password":null}`, nil},
		{"nested", `{"password":{"x":"` + secret + `"}}`, nil},
		{"empty", `{"password":""}`, nil},
		{"bad-file", `{"fps":"` + secret + `"}`, nil},
		{"bad-cli", `{}`, []string{"--fps=" + secret}},
		{"conflict-file", `{"password":"` + secret + `","password-file":"secret.txt"}`, nil},
		{"conflict-cli", `{}`, []string{"--password=" + secret, "--password-file=secret.txt"}},
		{"typo-cli", `{}`, []string{"--passwords=" + secret}},
		{"unexpected", `{}`, []string{"--", secret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("serve", flag.ContinueOnError)
			var b bytes.Buffer
			fs.SetOutput(&b)
			fs.String("password", "", "")
			fs.String("password-file", "", "")
			fs.Int("fps", 5, "")
			err := Parse(fs, append([]string{"--config", file(t, tc.body)}, tc.args...))
			if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(b.String(), secret) {
				t.Fatal("invalid input accepted or value echoed")
			}
		})
	}
}
func TestRouting(t *testing.T) {
	path := file(t, `{"protocol":"rdp"}`)
	if got, err := Protocol([]string{"--config", path}); got != "rdp" || err != nil {
		t.Fatal(got, err)
	}
	t.Setenv("GO_DESKTOP_PROTOCOL", "session")
	if got, err := Protocol([]string{"--config", path}); got != "session" || err != nil {
		t.Fatal(got, err)
	}
	if got, err := Protocol([]string{"--config", path, "--password", "--protocol=rdp", "--protocol=vnc", "--", "--protocol=rdp"}); got != "vnc" || err != nil {
		t.Fatal(got, err)
	}
}

func TestCanonicalBooleanAndProtocol(t *testing.T) {
	p := file(t, `{"allow-clipboard":true,"protocol":"vnc"}`)
	t.Setenv("GO_DESKTOP_ALLOW_CLIPBOARD", "false")
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	allow := fs.Bool("allow-clipboard", true, "")
	protocol := fs.String("protocol", "rfb", "")
	if e := Parse(fs, []string{"--config", p, "--allow-clipboard=true"}); e != nil || !*allow || *protocol != "rfb" {
		t.Fatal("canonical boolean or protocol resolution", e)
	}
}
