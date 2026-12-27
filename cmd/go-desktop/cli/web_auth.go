package cli

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"github.com/VaalaCat/go-desktop/protocol/session"
)

const webCookieName = "gd_session"

type webAuth struct {
	passwordHash [sha256.Size]byte
	mu           sync.Mutex
	// 按签发顺序存储，达到上限后替换最早签发的令牌。
	tokens [64]string
	next   int
}

func newWebAuth(password string) *webAuth {
	return &webAuth{passwordHash: sha256.Sum256([]byte(password))}
}

// login 校验密码并签发浏览器会话令牌。
func (a *webAuth) login(w http.ResponseWriter, r *http.Request) {
	// 1. 检查来源并比对固定长度的摘要。
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	fail := func(status int, code, message string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(session.ErrorDetails{Code: code, Message: message})
	}
	if !sameOrigin(r) {
		fail(http.StatusForbidden, "origin-denied", "Origin does not match this server")
		return
	}
	var body struct {
		Password *string `json:"password"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := decoder.Decode(&body); err != nil || body.Password == nil || decoder.Decode(new(any)) != io.EOF {
		fail(http.StatusBadRequest, "invalid-argument", "Invalid request")
		return
	}
	hash := sha256.Sum256([]byte(*body.Password))
	if subtle.ConstantTimeCompare(hash[:], a.passwordHash[:]) != 1 {
		fail(http.StatusUnauthorized, "auth-failed", "Incorrect password")
		return
	}

	// 2. 保存新令牌并同时返回 JSON 和 Cookie。
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		fail(http.StatusInternalServerError, "internal", "Could not issue session token")
		return
	}
	token := hex.EncodeToString(random[:])
	a.mu.Lock()
	a.tokens[a.next] = token
	a.next = (a.next + 1) % len(a.tokens)
	a.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: webCookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
}

// authenticate 返回用于绑定主通道和预览通道的令牌。
func (a *webAuth) authenticate(r *http.Request) (string, bool) {
	// 1. 优先检查显式令牌，找不到时再检查 Cookie。
	if a == nil {
		return "", true
	}
	queryToken := r.URL.Query().Get("token")
	var cookieToken string
	if cookie, err := r.Cookie(webCookieName); err == nil {
		cookieToken = cookie.Value
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, token := range []string{queryToken, cookieToken} {
		if len(token) != 64 {
			continue
		}
		for _, known := range a.tokens {
			if subtle.ConstantTimeCompare([]byte(token), []byte(known)) == 1 {
				return token, true
			}
		}
	}
	return "", false
}
