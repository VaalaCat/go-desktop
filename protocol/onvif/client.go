package onvif

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DeviceNamespace = "http://www.onvif.org/ver10/device/wsdl"
	MediaNamespace  = "http://www.onvif.org/ver10/media/wsdl"
	Media2Namespace = "http://www.onvif.org/ver20/media/wsdl"
	schemaNS        = "http://www.onvif.org/ver10/schema"
)

var (
	ErrUnauthorized      = errors.New("onvif: authorization failed")
	ErrInvalidEndpoint   = errors.New("onvif: invalid endpoint")
	ErrUntrustedEndpoint = errors.New("onvif: service endpoint outside device origin")
	ErrInvalidResponse   = errors.New("onvif: invalid SOAP response")
	ErrResponseTooLarge  = errors.New("onvif: SOAP response exceeds limit")
	ErrUnsupportedAuth   = errors.New("onvif: unsupported authentication challenge")
)

type AuthMode uint8

const (
	// AuthDigest is the default. Credentials, if supplied, are sent only
	// after an HTTP Digest challenge; Basic is never selected automatically.
	AuthDigest AuthMode = iota
	// AuthUsernameToken enables legacy WS-Security PasswordDigest.
	// Prefer Digest over TLS on devices supporting it.
	AuthUsernameToken
)

// Config sets one device's trust and authentication boundary. Endpoint must
// be an absolute HTTP(S) device service URI selected by the caller. Credentials
// are kept private by Client; HTTP redirects and off-origin service access
// are disabled. AllowServiceEndpoint permits exceptions to the origin check
// after explicit caller approval. It is never invoked for redirects.
//
// HTTPClient is optional and may supply a pinned TLS config or custom
// RoundTripper (for SSH tunnels etc.). Its redirects and Cookie Jar are
// disabled on a private copy. The supplied transport must be trusted.
// By default the transport uses no environment HTTP proxies.
type Config struct {
	Endpoint             string
	Username             string
	Password             string
	Auth                 AuthMode
	AllowInsecureHTTP    bool // explicit legacy trust for authenticated plaintext HTTP
	AllowServiceEndpoint func(*url.URL) bool
	HTTPClient           *http.Client
	Timeout              time.Duration
	MaxResponseBytes     int64
	// ClockOffset applies only to UsernameToken (for camera clock skew).
	ClockOffset time.Duration
}

// Client is safe for concurrent reads with a concurrent-safe transport and
// optional endpoint-policy callback. There is no network activity in New.
type Client struct {
	device            *url.URL
	user, password    string
	auth              AuthMode
	allowInsecureHTTP bool
	allowEndpoint     func(*url.URL) bool
	http              *http.Client
	ownedTransport    *http.Transport
	timeout           time.Duration
	maxResponse       int64
	clockOffset       time.Duration
	digestMu          sync.Mutex
	digestCounts      map[digestKey]digestCount
	digestTick        uint64
}

// New creates a read-only ONVIF device client.
func New(cfg Config) (*Client, error) {
	u, err := parseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	if cfg.Auth != AuthDigest && cfg.Auth != AuthUsernameToken {
		return nil, ErrUnsupportedAuth
	}
	if len(cfg.Username) > 1024 || len(cfg.Password) > 4096 || (cfg.Username == "" && cfg.Password != "") || strings.ContainsAny(cfg.Username, "\r\n\x00") || strings.Contains(cfg.Username, ":") {
		return nil, errors.New("onvif: invalid credentials")
	}
	if cfg.Auth == AuthUsernameToken && cfg.Username == "" {
		return nil, errors.New("onvif: UsernameToken requires credentials")
	}
	if cfg.Username != "" && u.Scheme == "http" && !cfg.AllowInsecureHTTP {
		return nil, errors.New("onvif: authenticated HTTP requires explicit AllowInsecureHTTP")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 8 * time.Second
	}
	if cfg.Timeout <= 0 || cfg.Timeout > time.Minute {
		return nil, errors.New("onvif: invalid SOAP timeout")
	}
	if cfg.MaxResponseBytes == 0 {
		cfg.MaxResponseBytes = 2 << 20
	}
	if cfg.MaxResponseBytes < 1024 || cfg.MaxResponseBytes > 32<<20 {
		return nil, errors.New("onvif: invalid SOAP response limit")
	}
	h := &http.Client{}
	var owned *http.Transport
	if cfg.HTTPClient != nil {
		*h = *cfg.HTTPClient
	}
	if h.Transport == nil {
		owned = &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: cfg.Timeout, MaxResponseHeaderBytes: 64 << 10, IdleConnTimeout: 30 * time.Second, MaxIdleConnsPerHost: 2, ForceAttemptHTTP2: true}
		h.Transport = owned
	}
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	h.Jar = nil
	return &Client{device: u, user: cfg.Username, password: cfg.Password, auth: cfg.Auth, allowInsecureHTTP: cfg.AllowInsecureHTTP, allowEndpoint: cfg.AllowServiceEndpoint, http: h, ownedTransport: owned, timeout: cfg.Timeout, maxResponse: cfg.MaxResponseBytes, clockOffset: cfg.ClockOffset}, nil
}

// Close releases idle connections owned by this client. Caller-supplied
// transports remain caller-owned. It does not cancel in-flight requests.
func (c *Client) Close() error {
	if c.ownedTransport != nil {
		c.ownedTransport.CloseIdleConnections()
	}
	return nil
}

func parseEndpoint(raw string) (*url.URL, error) {
	if len(raw) > 4096 {
		return nil, ErrInvalidEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return nil, ErrInvalidEndpoint
	}
	return u, nil
}
func originPort(u *url.URL) string {
	if s := u.Port(); s != "" {
		return s
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
func sameOrigin(x, y *url.URL) bool {
	return x.Scheme == y.Scheme && strings.EqualFold(x.Hostname(), y.Hostname()) && originPort(x) == originPort(y)
}
func (c *Client) checkEndpoint(raw string) (*url.URL, error) {
	u, err := parseEndpoint(raw)
	if err != nil {
		return nil, err
	}
	if c.device.Scheme == "https" && u.Scheme != "https" {
		return nil, ErrUntrustedEndpoint
	}
	if c.user != "" && u.Scheme == "http" && !c.allowInsecureHTTP {
		return nil, ErrUntrustedEndpoint
	}
	if !sameOrigin(c.device, u) {
		if c.allowEndpoint == nil {
			return nil, ErrUntrustedEndpoint
		}
		copyURL := *u // callback cannot mutate the actual request URL.
		if !c.allowEndpoint(&copyURL) {
			return nil, ErrUntrustedEndpoint
		}
	}
	return u, nil
}

type StatusError struct{ StatusCode int }

func (e *StatusError) Error() string { return fmt.Sprintf("onvif: HTTP status %d", e.StatusCode) }

// FaultError deliberately does not expose raw device fault text or details,
// which may reflect request data or credentials.
type FaultError struct{ Code string }

func (e *FaultError) Error() string { return "onvif: SOAP fault" }
func (e *FaultError) Unwrap() error {
	if e.Code == "NotAuthorized" {
		return ErrUnauthorized
	}
	return nil
}

func (c *Client) call(ctx context.Context, endpoint *url.URL, ns, op, body string, dest any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	header := ""
	if c.auth == AuthUsernameToken {
		header = usernameToken(c.user, c.password, time.Now().Add(c.clockOffset))
	}
	action := ns + "/" + op
	// The operation/namespace are internal constants; caller-supplied text
	// has already been escaped. Credentials are never included in URLs.
	payload := []byte(`<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="` + soapNS + `" xmlns:t="` + ns + `" xmlns:tt="` + schemaNS + `"><s:Header>` + header + `</s:Header><s:Body><t:` + op + `>` + body + `</t:` + op + `></s:Body></s:Envelope>`)
	send := func(auth string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
		if err != nil {
			return nil, ErrInvalidEndpoint
		}
		req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8; action="`+action+`"`)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Do not forward *url.Error or arbitrary transport errors (query
			// strings or credentials may be embedded in their error text).
			return nil, errors.New("onvif: SOAP transport failed")
		}
		return resp, nil
	}
	resp, err := send("")
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.auth == AuthDigest && c.user != "" {
		challenge := resp.Header.Values("WWW-Authenticate")
		resp.Body.Close()
		auth, err := c.digestHeader(challenge, endpoint)
		if err != nil {
			return err
		}
		resp, err = send(auth)
		if err != nil {
			return err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &StatusError{resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponse+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrInvalidResponse
	}
	if int64(len(b)) > c.maxResponse {
		return ErrResponseTooLarge
	}
	// Decode envelope in one pass; retain expanded namespace bindings while
	// decoding the Body (prefix declarations may be on Envelope).
	dec := xml.NewDecoder(bytes.NewReader(b))
	if err = decodeEnvelope(dec, ns, op, dest); err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &StatusError{resp.StatusCode}
	}
	return nil
}

func decodeEnvelope(dec *xml.Decoder, ns, op string, dest any) error {
	root, header, body, closed := false, false, false, false
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			if root && body && closed {
				return nil
			}
			return ErrInvalidResponse
		}
		if err != nil {
			return ErrInvalidResponse
		}
		switch t := token.(type) {
		case xml.StartElement:
			if closed {
				return ErrInvalidResponse
			}
			if !root {
				if t.Name != (xml.Name{Space: soapNS, Local: "Envelope"}) {
					return ErrInvalidResponse
				}
				root = true
				continue
			}
			switch t.Name {
			case (xml.Name{Space: soapNS, Local: "Header"}):
				if header || body {
					return ErrInvalidResponse
				}
				header = true
				if err = dec.Skip(); err != nil {
					return ErrInvalidResponse
				}
			case (xml.Name{Space: soapNS, Local: "Body"}):
				if body {
					return ErrInvalidResponse
				}
				body = true
				if err = decodeBody(dec, ns, op, dest); err != nil {
					return err
				}
			default:
				return ErrInvalidResponse
			}
		case xml.EndElement:
			if !root || closed || !body || t.Name != (xml.Name{Space: soapNS, Local: "Envelope"}) {
				return ErrInvalidResponse
			}
			closed = true
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return ErrInvalidResponse
			}
		case xml.Directive:
			return ErrInvalidResponse
		}
	}
}

func decodeBody(dec *xml.Decoder, ns, op string, dest any) error {
	seen := false
	for {
		t, err := dec.Token()
		if err != nil {
			return ErrInvalidResponse
		}
		switch v := t.(type) {
		case xml.StartElement:
			if seen {
				return ErrInvalidResponse
			}
			seen = true
			if v.Name == (xml.Name{Space: soapNS, Local: "Fault"}) {
				var f struct {
					Code struct {
						Value   string
						Subcode struct{ Value string }
					}
				}
				if dec.DecodeElement(&f, &v) != nil {
					return ErrInvalidResponse
				}
				code := localQName(f.Code.Subcode.Value)
				if code == "" {
					code = localQName(f.Code.Value)
				}
				return &FaultError{Code: code}
			}
			if v.Name != (xml.Name{Space: ns, Local: op + "Response"}) {
				return ErrInvalidResponse
			}
			if dec.DecodeElement(dest, &v) != nil {
				return ErrInvalidResponse
			}
		case xml.EndElement:
			if seen && v.Name == (xml.Name{Space: soapNS, Local: "Body"}) {
				return nil
			}
			return ErrInvalidResponse
		case xml.CharData:
			if len(bytes.TrimSpace(v)) > 0 {
				return ErrInvalidResponse
			}
		}
	}
}
func localQName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 64 {
		return ""
	}
	for _, ch := range s {
		if ch < '0' || (ch > '9' && ch < 'A') || (ch > 'Z' && ch < 'a') || ch > 'z' {
			return ""
		}
	}
	return s
}
func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
