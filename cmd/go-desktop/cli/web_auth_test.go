package cli

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VaalaCat/go-desktop/protocol/session"
	ws "github.com/coder/websocket"
)

func TestWebAuthNativeSession(t *testing.T) {
	const password = "a longer Native Session password"
	summary, stop := runServeForTest(t, t.Context(), "--http=127.0.0.1:0", "--vnc-listen=", "--rdp-listen=", "--password="+password)
	defer stop()
	baseURL := strings.Fields(strings.Split(summary, "\n")[1])[2]
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http")
	ctx := t.Context()
	post := func(pass string) (*http.Response, map[string]string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"password": pass})
		r, err := http.Post(baseURL+"/api/auth", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var value map[string]string
		if err := json.NewDecoder(r.Body).Decode(&value); err != nil {
			t.Fatal(err)
		}
		return r, value
	}
	if r, value := post("wrong"); r.StatusCode != http.StatusUnauthorized || value["code"] != "auth-failed" || value["message"] != "Incorrect password" || len(r.Cookies()) != 0 {
		t.Fatalf("bad password response: %s %v", r.Status, value)
	}
	for _, path := range []string{"/session", "/session/preview?sid=fixture"} {
		if conn, r, err := ws.Dial(ctx, wsURL+path, nil); r == nil || r.StatusCode != http.StatusUnauthorized || err == nil {
			if conn != nil {
				conn.CloseNow()
			}
			t.Fatalf("unauthenticated %s: %v %v", path, r, err)
		}
	}
	r, value := post(password)
	token := value["token"]
	decoded, err := hex.DecodeString(token)
	cookies := r.Cookies()
	if r.StatusCode != http.StatusOK || err != nil || len(decoded) != 32 || len(cookies) != 1 || invalidWebCookie(cookies[0], token) {
		t.Fatalf("bad login response: %s %s", r.Status, r.Header.Get("Set-Cookie"))
	}
	for _, tc := range []struct {
		path    string
		headers http.Header
	}{
		{"/session", http.Header{"Cookie": []string{webCookieName + "=" + token}}},
		{"/session?token=" + token, nil},
	} {
		conn, _, err := ws.Dial(ctx, wsURL+tc.path, &ws.DialOptions{HTTPHeader: tc.headers})
		if err != nil {
			t.Fatal(err)
		}
		peer, err := session.Connect(ctx, ws.NetConn(ctx, conn, ws.MessageBinary), session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames})
		if err != nil {
			t.Fatal(err)
		}
		if f, err := peer.NextFrame(ctx); err != nil || f.Buffer == nil {
			t.Fatalf("native frame: %v", err)
		}
		peer.Close()
	}
	if conn, r, err := ws.Dial(ctx, wsURL+"/vnc", nil); r == nil || r.StatusCode != http.StatusServiceUnavailable || err == nil {
		if conn != nil {
			conn.CloseNow()
		}
		t.Fatalf("VNC must not become unauthenticated with a long Web password: %v %v", r, err)
	}
}

func invalidWebCookie(c *http.Cookie, token string) bool {
	return c.Name != webCookieName || c.Value != token || c.Path != "/" || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteLaxMode
}

func TestWebAuthErrorJSON(t *testing.T) {
	for _, tc := range []struct {
		name, origin, body, code string
		status                   int
	}{
		{name: "malformed request", body: `{"password":`, code: "invalid-argument", status: http.StatusBadRequest},
		{name: "missing password", body: `{}`, code: "invalid-argument", status: http.StatusBadRequest},
		{name: "trailing body", body: `{"password":"correct"}{}`, code: "invalid-argument", status: http.StatusBadRequest},
		{name: "wrong password", body: `{"password":"wrong"}`, code: "auth-failed", status: http.StatusUnauthorized},
		{name: "foreign origin", origin: "https://elsewhere.invalid", body: `{"password":"correct"}`, code: "origin-denied", status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://localhost/api/auth", strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			newWebAuth("correct").login(w, r)
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || len(out) != 2 || out["code"] != tc.code || out["message"] == "" || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body)
			}
		})
	}
}
