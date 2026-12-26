package cli

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"

	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

type vncAuthFlags struct {
	plaintext    *string
	passwordFile *string
	trustedNone  *bool
}

func addVNCAuthFlags(fs *flag.FlagSet) vncAuthFlags {
	fs.Bool("allow-remote", false, "deprecated; remote VNC connections are allowed by default")
	return vncAuthFlags{
		plaintext:    fs.String("password", "", "VNC password: 1–8 bytes (ASCII recommended, no NUL or newline)"),
		passwordFile: fs.String("password-file", "", "private file containing the password"),
		trustedNone:  fs.Bool("trusted-none", false, "use no VNC credentials; required for Session TCP capture"),
	}
}

// VNCAuth uses at most eight bytes. Do not silently truncate a longer
// password. ASCII text is recommended for compatibility with standard viewers.
// Credential values are never printed in diagnostics.
func (a vncAuthFlags) password() (string, error) {
	env := *a.plaintext
	path := *a.passwordFile
	if *a.trustedNone {
		if env != "" || path != "" {
			return "", fmt.Errorf("-trusted-none cannot be combined with VNC credentials")
		}
		return "", nil
	}
	if env != "" && path != "" {
		return "", fmt.Errorf("choose either -password or -password-file, not both")
	}
	if env == "" && path == "" {
		return "", nil
	}
	p := env
	if path != "" {
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() {
			return "", fmt.Errorf("VNC password file must be a readable regular file (not a symlink)")
		}
		if runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
			return "", fmt.Errorf("VNC password file must not be readable/writable by group or others (chmod 600)")
		}
		f, e := os.Open(path)
		if e != nil {
			return "", fmt.Errorf("unable to open VNC password file")
		}
		defer f.Close()
		b, e := io.ReadAll(io.LimitReader(f, 11))
		if e != nil {
			return "", fmt.Errorf("unable to read VNC password file")
		}
		p = string(b)
		if strings.HasSuffix(p, "\n") {
			p = strings.TrimSuffix(strings.TrimSuffix(p, "\n"), "\r")
		}
	}
	return p, ValidateVNCPassword(p)
}
func (a vncAuthFlags) hasCredentials() bool { return *a.plaintext != "" || *a.passwordFile != "" }

// ValidateVNCPassword 校验显式 VNCAuth 密码的长度和字节。
func ValidateVNCPassword(password string) error {
	// 1. 拒绝空值、超长值及 NUL、CR 或 LF。
	if len(password) < 1 || len(password) > 8 || strings.ContainsAny(password, "\x00\r\n") {
		return fmt.Errorf("VNCAuth requires 1–8 password bytes without NUL, CR or LF")
	}
	return nil
}

func (a vncAuthFlags) stdioServer(cfg *rfb.ServerConfig) error {
	if a.hasCredentials() {
		return fmt.Errorf("trusted stdio does not accept VNC credentials")
	}
	cfg.AllowNone = true
	return nil
}

func (a vncAuthFlags) client(addr string) (rfb.ClientConfig, error) {
	p, err := a.password()
	if err != nil {
		return rfb.ClientConfig{}, err
	}
	if strings.HasPrefix(addr, "ws://") || strings.HasPrefix(addr, "wss://") {
		u, err := url.Parse(addr)
		if err != nil || u.Hostname() == "" || u.User != nil {
			return rfb.ClientConfig{}, fmt.Errorf("invalid WebSocket URL")
		}
	} else if _, _, err := net.SplitHostPort(addr); err != nil {
		return rfb.ClientConfig{}, err
	}
	return rfb.ClientConfig{AllowNone: p == "", VNCPassword: p}, nil
}

func resolveNativeVNCRights(viewOnly bool, input, clipboard *bool, resize, manageVirtual bool) error {
	if viewOnly {
		if resize || manageVirtual {
			return fmt.Errorf("-view-only cannot grant display resize or virtual output management")
		}
		*input = false
		*clipboard = false
	}
	return nil
}

type vncTLSFlags struct{ cert, key *string }

func addVNCTLSFlags(fs *flag.FlagSet) vncTLSFlags {
	return vncTLSFlags{fs.String("tls-cert", "", "optional PEM HTTPS/WSS certificate (requires -http; not TCP VNC TLS)"), fs.String("tls-key", "", "optional PEM HTTPS/WSS private key (requires -tls-cert)")}
}
func (f vncTLSFlags) validateStdio() error {
	if *f.cert != "" || *f.key != "" {
		return fmt.Errorf("-tls-cert and -tls-key are not supported on stdio")
	}
	return nil
}
