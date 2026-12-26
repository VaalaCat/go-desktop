package onvif

import (
	"crypto/md5" // legacy ONVIF Digest interoperability
	"crypto/rand"
	"crypto/sha1" // WS-Security UsernameToken PasswordDigest
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"hash"
	"net/url"
	"strings"
	"time"
)

const wsseNS = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"
const wsuNS = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd"
const passwordDigestURI = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest"
const nonceBase64URI = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary"

func usernameToken(user, password string, t time.Time) string {
	var nonce [24]byte
	rand.Read(nonce[:])
	created := t.UTC().Format("2006-01-02T15:04:05Z")
	h := sha1.New()
	_, _ = h.Write(nonce[:])
	_, _ = h.Write([]byte(created))
	_, _ = h.Write([]byte(password))
	return `<wsse:Security xmlns:wsse="` + wsseNS + `" xmlns:wsu="` + wsuNS + `"><wsse:UsernameToken><wsse:Username>` + escape(user) + `</wsse:Username><wsse:Password Type="` + passwordDigestURI + `">` + base64.StdEncoding.EncodeToString(h.Sum(nil)) + `</wsse:Password><wsse:Nonce EncodingType="` + nonceBase64URI + `">` + base64.StdEncoding.EncodeToString(nonce[:]) + `</wsse:Nonce><wsu:Created>` + created + `</wsu:Created></wsse:UsernameToken></wsse:Security>`
}

// splitAuth separates comma-delimited challenge fields while preserving
// comma characters inside quoted strings. Authentication values are bounded
// by the HTTP header limit; malformed input is rejected rather than echoed.
func splitAuth(s string) []string {
	var parts []string
	start := 0
	quoted := false
	escaped := false
	for i, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if quoted && r == '\\' {
			escaped = true
			continue
		}
		if r == '"' {
			quoted = !quoted
			continue
		}
		if r == ',' && !quoted {
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if quoted || escaped {
		return nil
	}
	return append(parts, strings.TrimSpace(s[start:]))
}
func authChallenges(headers []string) []map[string]string {
	var out []map[string]string
	for _, header := range headers {
		var current map[string]string
		bad := false
		flush := func() {
			if current != nil && !bad {
				out = append(out, current)
			}
			current = nil
			bad = false
		}
		for _, part := range splitAuth(header) {
			// The beginning of a challenge has a scheme token followed
			// by whitespace, not '='. Subsequent parts are auth-param.
			head, rest, space := strings.Cut(part, " ")
			if !space {
				head, rest, space = strings.Cut(part, "\t")
			}
			if space && !strings.Contains(head, "=") && !strings.HasPrefix(strings.TrimSpace(rest), "=") {
				flush()
				if !strings.EqualFold(head, "Digest") {
					continue
				}
				current = make(map[string]string)
				part = strings.TrimSpace(rest)
			}
			if current == nil {
				continue
			}
			key, value, ok := strings.Cut(part, "=")
			key = strings.ToLower(strings.TrimSpace(key))
			value = strings.TrimSpace(value)
			if !ok || key == "" {
				bad = true
				continue
			}
			if _, ok = current[key]; ok {
				bad = true
				continue
			}
			if strings.HasPrefix(value, `"`) {
				if !strings.HasSuffix(value, `"`) || len(value) < 2 {
					bad = true
					continue
				}
				var b strings.Builder
				esc := false
				for _, r := range value[1 : len(value)-1] {
					if esc {
						b.WriteRune(r)
						esc = false
						continue
					}
					if r == '\\' {
						esc = true
						continue
					}
					if r == '"' {
						bad = true
						break
					}
					b.WriteRune(r)
				}
				if esc {
					bad = true
				}
				value = b.String()
			} else if strings.ContainsAny(value, " \t\"") {
				bad = true
			}
			if strings.ContainsAny(value, "\r\n\x00") {
				bad = true
			}
			current[key] = value
		}
		flush()
	}
	return out
}

type digestChallenge struct {
	h                         func() hash.Hash
	name                      string
	realm, nonce, opaque, qop string
	hasOpaque, session        bool
	score                     int
}

func chooseDigest(headers []string) (digestChallenge, error) {
	var best digestChallenge
	for _, m := range authChallenges(headers) {
		var c digestChallenge
		alg := strings.ToUpper(m["algorithm"])
		switch alg {
		case "", "MD5":
			c.name, c.h, c.score = "MD5", md5.New, 1
		case "MD5-SESS":
			c.name, c.h, c.score, c.session = "MD5-sess", md5.New, 1, true
		case "SHA-256":
			c.name, c.h, c.score = "SHA-256", sha256.New, 2
		case "SHA-256-SESS":
			c.name, c.h, c.score, c.session = "SHA-256-sess", sha256.New, 2, true
		default:
			continue
		}
		var ok bool
		c.realm, ok = m["realm"]
		if !ok {
			continue
		}
		c.nonce = m["nonce"]
		if c.nonce == "" || len(c.nonce) > 1024 || len(c.realm) > 1024 {
			continue
		}
		c.opaque, c.hasOpaque = m["opaque"]
		if strings.EqualFold(m["userhash"], "true") {
			continue
		}
		if q, ok := m["qop"]; ok {
			for _, v := range strings.Split(q, ",") {
				if strings.EqualFold(strings.TrimSpace(v), "auth") {
					c.qop = "auth"
					break
				}
			}
			if c.qop == "" {
				continue
			}
		}
		if c.score > best.score {
			best = c
		}
	}
	if best.h == nil {
		return best, ErrUnsupportedAuth
	}
	return best, nil
}

type digestKey struct{ origin, realm, nonce, algorithm string }
type digestCount struct {
	count uint32
	used  uint64
}

// qop nonce-count is monotonic per endpoint/realm/nonce, even when a device
// repeats a challenge on independent SOAP operations. Bound state retained
// from untrusted server challenge values; never reuse counters on overflow.
func (client *Client) digestHeader(headers []string, endpoint *url.URL) (string, error) {
	c, err := chooseDigest(headers)
	if err != nil {
		return "", err
	}
	user, password, uri := client.user, client.password, endpoint.RequestURI()
	var count uint32 = 1
	if c.qop != "" {
		key := digestKey{endpoint.Scheme + "://" + strings.ToLower(endpoint.Hostname()) + ":" + originPort(endpoint), c.realm, c.nonce, c.name}
		client.digestMu.Lock()
		if client.digestCounts == nil {
			client.digestCounts = make(map[digestKey]digestCount)
		}
		previous, exists := client.digestCounts[key]
		if previous.count == ^uint32(0) {
			client.digestMu.Unlock()
			return "", ErrUnsupportedAuth
		}
		// Keep recent counters bounded. A returned, long-evicted nonce gets
		// a new cnonce; a strict server may reject it, rather than accepting
		// a stale/replayed Authorization value.
		if !exists && len(client.digestCounts) >= 128 {
			var oldest digestKey
			var used uint64 = ^uint64(0)
			for k, v := range client.digestCounts {
				if v.used < used {
					oldest, used = k, v.used
				}
			}
			delete(client.digestCounts, oldest)
		}
		client.digestTick++
		count = previous.count + 1
		client.digestCounts[key] = digestCount{count, client.digestTick}
		client.digestMu.Unlock()
	}
	var random [16]byte
	rand.Read(random[:])
	cnonce := fmt.Sprintf("%x", random)
	hexHash := func(s string) string { h := c.h(); _, _ = h.Write([]byte(s)); return fmt.Sprintf("%x", h.Sum(nil)) }
	a1 := hexHash(user + ":" + c.realm + ":" + password)
	if c.session {
		a1 = hexHash(a1 + ":" + c.nonce + ":" + cnonce)
	}
	a2 := hexHash("POST:" + uri)
	nc := fmt.Sprintf("%08x", count)
	response := ""
	if c.qop == "auth" {
		response = hexHash(a1 + ":" + c.nonce + ":" + nc + ":" + cnonce + ":auth:" + a2)
	} else {
		response = hexHash(a1 + ":" + c.nonce + ":" + a2)
	}
	quote := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	fields := []string{"username=" + quote(user), "realm=" + quote(c.realm), "nonce=" + quote(c.nonce), "uri=" + quote(uri), "response=" + quote(response), "algorithm=" + c.name}
	if c.hasOpaque {
		fields = append(fields, "opaque="+quote(c.opaque))
	}
	if c.qop != "" {
		fields = append(fields, "qop=auth", "nc="+nc, "cnonce="+quote(cnonce))
	} else if c.session {
		fields = append(fields, "cnonce="+quote(cnonce))
	}
	return "Digest " + strings.Join(fields, ", "), nil
}
