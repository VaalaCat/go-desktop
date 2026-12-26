package onvif

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fixtureUser = "reader"
const fixturePassword = "fictional-password"
const fixtureToken = "a<&b"

func envelope(ns, op, body string) string {
	return `<s:Envelope xmlns:s="` + soapNS + `" xmlns:t="` + ns + `" xmlns:tt="` + schemaNS + `"><s:Body><t:` + op + `Response>` + body + `</t:` + op + `Response></s:Body></s:Envelope>`
}
func verifyDigest(r *http.Request, count int32) bool {
	parts := authChallenges([]string{r.Header.Get("Authorization")})
	if len(parts) != 1 {
		return false
	}
	m := parts[0]
	h := func(v string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(v))) }
	expected := h(h(fixtureUser+":camera,fixture:"+fixturePassword) + ":freshnonce:" + m["nc"] + ":" + m["cnonce"] + ":auth:" + h("POST:"+r.URL.RequestURI()))
	return m["algorithm"] == "SHA-256" && m["qop"] == "auth" && m["username"] == fixtureUser && m["realm"] == "camera,fixture" && m["uri"] == r.URL.RequestURI() && m["nonce"] == "freshnonce" && m["nc"] == fmt.Sprintf("%08x", count) && len(m["cnonce"]) == 32 && m["response"] == expected && m["opaque"] == "quoted"
}
func TestSOAPDeviceToMedia1AndMedia2(t *testing.T) {
	var url string
	var authenticated, challenged atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error("not POST")
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("Authorization") == "" {
			challenged.Add(1)
			w.Header().Add("WWW-Authenticate", `Digest realm="camera,fixture", nonce="weaknonce", algorithm=MD5, qop="auth"`)
			w.Header().Add("WWW-Authenticate", `Digest realm="camera,fixture", nonce="freshnonce", algorithm=SHA-256, qop="auth,auth-int", opaque="quoted"`)
			w.WriteHeader(401)
			return
		}
		if !verifyDigest(r, authenticated.Load()+1) {
			t.Error("incorrect HTTP Digest response")
			w.WriteHeader(401)
			return
		}
		authenticated.Add(1)
		wire, _ := io.ReadAll(r.Body)
		body := string(wire)
		if strings.Contains(body, fixturePassword) || strings.Contains(body, "UsernameToken") {
			t.Error("credential leaked in digest SOAP body")
		}
		op := ""
		for _, candidate := range []string{"GetCapabilities", "GetServices", "GetProfiles", "GetStreamUri", "GetDeviceInformation"} {
			if strings.Contains(body, "<t:"+candidate+">") {
				op = candidate
				break
			}
		}
		ns := DeviceNamespace
		if r.URL.Path == "/media1" {
			ns = MediaNamespace
		}
		if r.URL.Path == "/media2" {
			ns = Media2Namespace
		}
		if !strings.Contains(r.Header.Get("Content-Type"), `action="`+ns+"/"+op+`"`) {
			t.Error("incorrect SOAP action")
		}
		w.Header().Set("Content-Type", "application/soap+xml")
		switch op {
		case "GetDeviceInformation":
			fmt.Fprint(w, envelope(ns, op, `<t:Manufacturer>Fixture</t:Manufacturer><t:Model>VirtualCamera</t:Model><t:FirmwareVersion>1.0</t:FirmwareVersion><t:SerialNumber>fixture-only</t:SerialNumber><t:HardwareId>test</t:HardwareId>`))
		case "GetServices":
			fmt.Fprint(w, envelope(ns, op, `<t:Service><t:Namespace>`+MediaNamespace+`</t:Namespace><t:XAddr>`+url+`/media1</t:XAddr><t:Version><tt:Major>2</tt:Major><tt:Minor>0</tt:Minor></t:Version></t:Service><t:Service><t:Namespace>`+Media2Namespace+`</t:Namespace><t:XAddr>`+url+`/media2</t:XAddr></t:Service>`))
		case "GetCapabilities":
			fmt.Fprint(w, envelope(ns, op, `<t:Capabilities><tt:Media><tt:XAddr>`+url+`/media1</tt:XAddr><tt:StreamingCapabilities><tt:RTPMulticast>false</tt:RTPMulticast><tt:RTP_TCP>true</tt:RTP_TCP><tt:RTP_RTSP_TCP>true</tt:RTP_RTSP_TCP></tt:StreamingCapabilities></tt:Media></t:Capabilities>`))
		case "GetProfiles":
			if ns == Media2Namespace && !strings.Contains(body, "<t:Type>All</t:Type>") {
				t.Error("missing media2 configuration selection")
			}
			config := `<tt:Name>main</tt:Name><tt:Encoding>H264</tt:Encoding><tt:Resolution><tt:Width>1920</tt:Width><tt:Height>1080</tt:Height></tt:Resolution><tt:RateControl><tt:FrameRateLimit>30</tt:FrameRateLimit><tt:BitrateLimit>4096</tt:BitrateLimit></tt:RateControl>`
			if ns == Media2Namespace {
				config = `<t:Configurations><t:VideoEncoder token="enc">` + config + `</t:VideoEncoder></t:Configurations>`
			} else {
				config = `<tt:VideoEncoderConfiguration token="enc">` + config + `</tt:VideoEncoderConfiguration>`
			}
			fmt.Fprint(w, envelope(ns, op, `<t:Profiles token="a&lt;&amp;b" fixed="true"><tt:Name>Fixture</tt:Name>`+config+`</t:Profiles>`))
		case "GetStreamUri":
			if !strings.Contains(body, "<t:ProfileToken>a&lt;&amp;b</t:ProfileToken>") {
				t.Error("incorrect escaped profile token")
			}
			if ns == Media2Namespace {
				if !strings.Contains(body, "<t:Protocol>RTSP</t:Protocol>") {
					t.Error("wrong media2 transport")
				}
				fmt.Fprint(w, envelope(ns, op, `<t:Uri>rtsp://127.0.0.1:8554/fixture2</t:Uri>`))
			} else {
				if !strings.Contains(body, "<tt:Stream>RTP-Unicast</tt:Stream>") || !strings.Contains(body, "<tt:Protocol>RTSP</tt:Protocol>") {
					t.Error("wrong media1 transport")
				}
				fmt.Fprint(w, envelope(ns, op, `<t:MediaUri><tt:Uri>rtsp://127.0.0.1:8554/fixture1</tt:Uri><tt:InvalidAfterConnect>false</tt:InvalidAfterConnect><tt:InvalidAfterReboot>true</tt:InvalidAfterReboot><tt:Timeout>PT0S</tt:Timeout></t:MediaUri>`))
			}
		default:
			t.Error("unexpected operation")
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	url = srv.URL
	c, err := New(Config{Endpoint: url + "/onvif/device_service", Username: fixtureUser, Password: fixturePassword, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	id, err := c.DeviceInformation(ctx)
	if err != nil || id.Model != "VirtualCamera" || id.HardwareID != "test" {
		t.Fatalf("device information: %+v %v", id, err)
	}
	services, err := c.Services(ctx)
	if err != nil || len(services) != 2 {
		t.Fatalf("services: %v %v", services, err)
	}
	caps, err := c.Capabilities(ctx)
	if err != nil || caps.MediaXAddr != url+"/media1" || caps.RTPRTSPTCP == nil || !*caps.RTPRTSPTCP {
		t.Fatalf("capabilities: %+v %v", caps, err)
	}
	for i, service := range services {
		m, err := c.Media(service)
		if err != nil {
			t.Fatal(err)
		}
		p, err := m.Profiles(ctx)
		if err != nil || len(p) != 1 || p[0].Token != fixtureToken || p[0].VideoEncoder == nil || p[0].VideoEncoder.Resolution.Width != 1920 {
			t.Fatalf("profiles: %+v %v", p, err)
		}
		u, err := m.StreamURI(ctx, p[0].Token)
		if err != nil || u.URL.Path != fmt.Sprintf("/fixture%d", i+1) || u.URL.User != nil {
			t.Fatalf("stream uri: %+v %v", u, err)
		}
		if i == 0 && (u.InvalidAfterReboot == nil || !*u.InvalidAfterReboot || u.Timeout != "PT0S") {
			t.Fatal("missing Media1 lifetime metadata")
		}
	}
	if got := authenticated.Load(); got != 7 || challenged.Load() != 7 {
		t.Fatalf("wrong challenge request count: %d / %d", got, challenged.Load())
	}
}

func TestUsernameTokenLegacy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected HTTP authorization")
		}
		var token struct {
			Header struct {
				Security struct {
					UsernameToken struct{ Username, Password, Nonce, Created string }
				}
			}
		}
		if err := xml.NewDecoder(r.Body).Decode(&token); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		v := token.Header.Security.UsernameToken
		n, err := base64.StdEncoding.DecodeString(v.Nonce)
		sum := sha1.Sum(append(append(n, []byte(v.Created)...), []byte(fixturePassword)...))
		created, te := time.Parse(time.RFC3339, v.Created)
		if err != nil || te != nil || len(n) < 16 || v.Username != fixtureUser || v.Password != base64.StdEncoding.EncodeToString(sum[:]) || time.Since(created) > 10*time.Second {
			t.Error("invalid PasswordDigest token")
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, envelope(DeviceNamespace, "GetServices", ""))
	}))
	defer srv.Close()
	c, err := New(Config{Endpoint: srv.URL, Username: fixtureUser, Password: fixturePassword, Auth: AuthUsernameToken, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err = c.Services(context.Background()); err != nil || calls.Load() != 1 {
		t.Fatalf("legacy auth: %v", err)
	}
}

func TestTrustAndErrorLimits(t *testing.T) {
	var forbidden atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forbidden.Add(1); w.WriteHeader(500) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }))
	defer srv.Close()
	if _, err := New(Config{Endpoint: srv.URL, Username: fixtureUser, Password: fixturePassword}); err == nil {
		t.Fatal("authenticated plaintext accepted without opt-in")
	}
	c, err := New(Config{Endpoint: srv.URL, Username: fixtureUser, Password: fixturePassword, AllowInsecureHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err = c.Media(Service{Namespace: MediaNamespace, XAddr: other.URL}); !errors.Is(err, ErrUntrustedEndpoint) {
		t.Fatalf("off-origin: %v", err)
	}
	if _, err = c.Services(context.Background()); err == nil || forbidden.Load() != 0 {
		t.Fatalf("redirect unexpectedly followed: %v", err)
	}
	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, strings.Repeat("x", 2048)) }))
	defer small.Close()
	d, _ := New(Config{Endpoint: small.URL, MaxResponseBytes: 1024})
	defer d.Close()
	if _, err = d.Services(context.Background()); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("size limit: %v", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<s:Envelope xmlns:s="`+soapNS+`"><s:Body><s:Fault><s:Code><s:Value>s:Sender</s:Value><s:Subcode><s:Value>ter:NotAuthorized</s:Value></s:Subcode></s:Code><s:Reason>SECRET-DO-NOT-LOG</s:Reason></s:Fault></s:Body></s:Envelope>`)
	}))
	defer bad.Close()
	e, _ := New(Config{Endpoint: bad.URL})
	defer e.Close()
	if _, err = e.Services(context.Background()); !errors.Is(err, ErrUnauthorized) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("fault handling: %v", err)
	}
}

func TestDigestParser(t *testing.T) {
	c, err := chooseDigest([]string{`Basic realm="x", Digest realm = "x, y", nonce="z", qop="auth", algorithm=SHA-256, Basic realm="foo"`})
	if err != nil || c.realm != "x, y" || c.name != "SHA-256" {
		t.Fatalf("challenge parse: %+v %v", c, err)
	}
	for _, bad := range []string{`Basic realm="x"`, `Digest realm="r", nonce="n", qop="auth-int"`, `Digest realm="r", nonce="n", nonce="duplicate"`} {
		if _, err = chooseDigest([]string{bad}); !errors.Is(err, ErrUnsupportedAuth) {
			t.Fatalf("accepted unsupported challenge: %s", bad)
		}
	}
}
