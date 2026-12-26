// Package nla adapts a single-account NTLMv2 security context to CredSSP.
// NTLMv2 is a legacy protocol; only modern nonce-bound CredSSP over TLS is
// supported by the enclosing server. The host still authorizes the desktop.
package nla

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5" // MS-NLMP requires HMAC-MD5 for NTLMv2 proof and MIC.
	"crypto/rc4" // MS-NLMP requires RC4 for NTLM session-key exchange.
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"github.com/jfjallid/gofork/encoding/asn1"
	"sync"

	"github.com/jfjallid/go-smb/gss"
	"github.com/jfjallid/go-smb/ntlmssp"
	"github.com/jfjallid/go-smb/smb/unicode"
	yard "github.com/tailscale/yardparty/rdp"
)

// PasswordAuthenticator owns one account's NTLMv2 response key. Close when
// new handshakes should stop; existing contexts independently own their key.
type PasswordAuthenticator struct {
	mu           sync.Mutex
	user, domain string
	key          []byte
}

func NewPasswordAuthenticator(user, domain, password string) (*PasswordAuthenticator, error) {
	if user == "" || password == "" {
		return nil, errors.New("rdp: NLA requires an explicit account secret")
	}
	return &PasswordAuthenticator{user: user, domain: domain, key: ntlmssp.Ntowfv2(password, user, domain)}, nil
}
func (a *PasswordAuthenticator) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.key)
	a.key = nil
	return nil
}
func (a *PasswordAuthenticator) NewContext() (yard.SecurityContext, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.key) != 16 {
		return nil, errors.New("rdp: NLA authenticator closed")
	}
	return &securityContext{userWanted: a.user, domainWanted: a.domain, key: bytes.Clone(a.key), server: &ntlmssp.Server{TargetName: "GODESKTOP", NetBIOSName: "GODESKTOP", NetBIOSDomain: a.domain}}, nil
}

type securityContext struct {
	userWanted, domainWanted      string
	key                           []byte
	server                        *ntlmssp.Server
	session                       *ntlmssp.Session
	neg, chal, mechList, exported []byte
	leg                           int
	spnego, requireMechMIC        bool
	user, domain                  string
	inSeq, outSeq                 uint32
}

func (c *securityContext) Identity() (domain, user string) { return c.domain, c.user }

const requiredFlags = ntlmssp.FlgNegUnicode | ntlmssp.FlgNegNtLm | ntlmssp.FlgNegSign | ntlmssp.FlgNegSeal | ntlmssp.FlgNegExtendedSessionSecurity | ntlmssp.FlgNeg128

func (c *securityContext) Accept(token []byte) (out []byte, done bool, err error) {
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if len(token) < 1 || len(token) > 64<<10 || c.leg >= 2 {
		return nil, false, yard.ErrLogonFailure
	}
	raw := token
	switch c.leg {
	case 0:
		if !bytes.HasPrefix(token, []byte(ntlmssp.Signature)) {
			var init gss.NegTokenInit
			rest, e := asn1.UnmarshalWithParams(token, &init, "application")
			if token[0] != 0x60 || e != nil || len(rest) != 0 || !init.OID.Equal(gss.SpnegoOid) || len(init.Data.MechTypes) == 0 || len(init.Data.MechTokenMIC) != 0 {
				return nil, false, yard.ErrLogonFailure
			}
			found := false
			for _, oid := range init.Data.MechTypes {
				if oid.Equal(gss.NtLmSSPMechTypeOid) {
					found = true
				}
			}
			if !found {
				return nil, false, yard.ErrLogonFailure
			}
			c.spnego = true
			c.requireMechMIC = !init.Data.MechTypes[0].Equal(gss.NtLmSSPMechTypeOid)
			c.mechList, err = asn1.Marshal(init.Data.MechTypes)
			if err != nil {
				return nil, false, err
			}
			raw = init.Data.MechToken
			if c.requireMechMIC && !bytes.HasPrefix(raw, []byte(ntlmssp.Signature)) {
				// RFC4178 fallback: select offered NTLM, request list MIC
				// and wait for its negotiate token, without processing
				// another mechanism's optimistic token.
				c.leg = -1
				resp := gss.NegTokenResp{State: asn1.Enumerated(gss.GssStateRequestMic), SupportedMech: gss.NtLmSSPMechTypeOid}
				out, err = resp.MarshalBinary()
				return out, false, err
			}
		}
		out, err = c.challenge(raw)
		return out, false, err
	case -1:
		var resp gss.NegTokenResp
		rest, e := asn1.UnmarshalWithParams(token, &resp, "explicit,tag:1")
		if token[0] != 0xa1 || e != nil || len(rest) != 0 || len(resp.ResponseToken) == 0 || len(resp.MechListMIC) != 0 || len(resp.SupportedMech) != 0 && !resp.SupportedMech.Equal(gss.NtLmSSPMechTypeOid) {
			return nil, false, yard.ErrLogonFailure
		}
		out, err = c.challenge(resp.ResponseToken)
		return out, false, err
	case 1:
		var mic []byte
		if c.spnego {
			var resp gss.NegTokenResp
			rest, e := asn1.UnmarshalWithParams(token, &resp, "explicit,tag:1")
			if token[0] != 0xa1 || e != nil || len(rest) != 0 || len(resp.ResponseToken) == 0 || len(resp.SupportedMech) != 0 && !resp.SupportedMech.Equal(gss.NtLmSSPMechTypeOid) || resp.State != 0 && resp.State != 1 {
				return nil, false, yard.ErrLogonFailure
			}
			raw = resp.ResponseToken
			mic = resp.MechListMIC
		} else if !bytes.HasPrefix(raw, []byte(ntlmssp.Signature)) {
			return nil, false, yard.ErrLogonFailure
		}
		auth, e := c.server.AcceptAuthenticate(raw)
		if e != nil {
			return nil, false, yard.ErrLogonFailure
		}
		c.exported, e = c.verify(raw, auth)
		if e != nil {
			return nil, false, yard.ErrLogonFailure
		}
		// SPNEGO mechListMIC is a GSS mechanism MIC with direction-specific
		// session keys. Reset the RC4 stream after that MIC per MS-SPNG;
		// preserve its sequence number consumption for CredSSP.
		clear(c.key)
		c.key = nil
		var replyMIC []byte
		if c.requireMechMIC && len(mic) == 0 {
			return nil, false, yard.ErrLogonFailure
		}
		if c.spnego && len(mic) != 0 {
			if len(mic) != 16 {
				return nil, false, yard.ErrLogonFailure
			}
			ms, e := c.server.MakeSession(c.exported)
			if e != nil {
				return nil, false, e
			}
			c.inSeq, e = ms.VerifyMACOnly(c.mechList, mic, 0)
			if e != nil {
				return nil, false, yard.ErrLogonFailure
			}
			replyMIC, c.outSeq = ms.SignOnly(c.mechList, 0)
		}
		c.session, e = c.server.MakeSession(c.exported)
		if e != nil {
			return nil, false, e
		}
		c.leg = 2
		if c.spnego {
			// Unlike gss.NegTokenResp, this does not omit accept-completed
			// (zero), which is a required terminal negotiation state.
			resp := struct {
				G struct {
					State         asn1.Enumerated       `asn1:"explicit,tag:0"`
					SupportedMech asn1.ObjectIdentifier `asn1:"explicit,optional,tag:1"`
					MechListMIC   []byte                `asn1:"explicit,optional,tag:3"`
				}
			}{}
			resp.G.State = 0
			resp.G.SupportedMech = gss.NtLmSSPMechTypeOid
			resp.G.MechListMIC = replyMIC
			out, e = asn1.Marshal(resp)
			if e != nil {
				return nil, false, e
			}
			out[0] = 0xa1
		}
		return out, true, nil
	}
	return nil, false, yard.ErrLogonFailure
}

func (c *securityContext) challenge(raw []byte) ([]byte, error) {
	if len(raw) < 16 || !bytes.HasPrefix(raw, []byte(ntlmssp.Signature)) || binary.LittleEndian.Uint32(raw[12:16])&requiredFlags != requiredFlags {
		return nil, yard.ErrLogonFailure
	}
	c.neg = bytes.Clone(raw)
	chal, err := c.server.AcceptNegotiate(raw)
	if err != nil || c.server.NegotiateFlags&requiredFlags != requiredFlags {
		return nil, yard.ErrLogonFailure
	}
	c.chal = chal
	c.leg = 1
	if !c.spnego {
		return bytes.Clone(chal), nil
	}
	state := gss.GssStateAcceptIncomplete
	if c.requireMechMIC {
		state = gss.GssStateRequestMic
	}
	resp := gss.NegTokenResp{State: asn1.Enumerated(state), SupportedMech: gss.NtLmSSPMechTypeOid, ResponseToken: chal}
	return resp.MarshalBinary()
}

// verify implements the MS-NLMP 3.3.2 NTLMv2 proof verification and
// 3.4.5 session-key exchange using Go's established crypto primitives;
// Type 1/2/3 parsing, generation, key derivation and signing/sealing are
// provided by go-smb. Strict MIC covers the exact original wire messages.
func (c *securityContext) verify(raw []byte, a *ntlmssp.Authenticate) ([]byte, error) {
	failure := yard.ErrLogonFailure
	if a == nil {
		return nil, failure
	}
	if a.NegotiateFlags&requiredFlags != requiredFlags {
		return nil, failure
	}
	// Type 3's DOMAIN_SUPPLIED and WORKSTATION_SUPPLIED describe the
	// message's own nonempty identity fields, not session security.
	// FreeRDP legitimately sets these even though Type 2 omits them.
	var messageFlags uint32
	if a.DomainNameLen > 0 {
		messageFlags |= ntlmssp.FlgNegOEMDomainSupplied
	}
	if a.WorkstationLen > 0 {
		messageFlags |= ntlmssp.FlgNegOEMWorkstationSupplied
	}
	extra := a.NegotiateFlags &^ (c.server.NegotiateFlags | messageFlags)
	if extra != 0 {
		return nil, failure
	}
	if a.NegotiateFlags&ntlmssp.FlgNegKeyExch != c.server.NegotiateFlags&ntlmssp.FlgNegKeyExch {
		return nil, failure
	}
	if len(a.MIC) != 16 {
		return nil, failure
	}
	if len(a.NtChallengeResponse) < 48 {
		return nil, failure
	}
	user, e := unicode.FromUnicodeString(a.UserName)
	if e != nil {
		return nil, failure
	}
	domain, e := unicode.FromUnicodeString(a.DomainName)
	if e != nil {
		return nil, failure
	}
	if subtle.ConstantTimeCompare([]byte(user), []byte(c.userWanted))&subtle.ConstantTimeCompare([]byte(domain), []byte(c.domainWanted)) != 1 {
		return nil, failure
	}
	// Do not permit payloads overlapping the MIC or header.
	micOffset := 64
	if a.NegotiateFlags&ntlmssp.FlgNegVersion != 0 {
		micOffset += 8
	}
	if len(raw) < micOffset+16 {
		return nil, failure
	}
	for _, field := range []struct {
		len uint16
		off uint32
	}{
		{a.LmChallengeResponseLen, a.LmChallengeResponseBufferOffset},
		{a.NtChallengeResponseLen, a.NtChallengResponseBufferOffset},
		{a.DomainNameLen, a.DomainNameBufferOffset},
		{a.UserNameLen, a.UserNameBufferOffset},
		{a.WorkstationLen, a.WorkstationBufferOffset},
		{a.EncryptedRandomSessionKeyLen, a.EncryptedRandomSessionKeyBufferOffset},
	} {
		if field.len > 0 && field.off < uint32(micOffset+16) {
			return nil, failure
		}
	}
	proof, blob := a.NtChallengeResponse[:16], a.NtChallengeResponse[16:]
	// NTLMv2 client challenge type, reserved bytes and AV-list bounds.
	if len(blob) < 32 || blob[0] != 1 || blob[1] != 1 || !bytes.Equal(blob[2:8], make([]byte, 6)) {
		return nil, failure
	}
	// Verify the exact NT proof over the challenge and original blob.
	h := hmac.New(md5.New, c.key)
	h.Write(c.server.Challenge[:])
	h.Write(blob)
	if !hmac.Equal(proof, h.Sum(nil)) {
		return nil, failure
	}
	h = hmac.New(md5.New, c.key)
	h.Write(proof)
	base := h.Sum(nil)
	defer clear(base)
	exported := bytes.Clone(base)
	if a.NegotiateFlags&ntlmssp.FlgNegKeyExch != 0 {
		if len(a.EncryptedRandomSessionKey) != 16 {
			clear(exported)
			return nil, failure
		}
		x, e := rc4.NewCipher(base)
		if e != nil {
			clear(exported)
			return nil, failure
		}
		x.XORKeyStream(exported, a.EncryptedRandomSessionKey)
		x.Reset()
	} else if len(a.EncryptedRandomSessionKey) != 0 {
		clear(exported)
		return nil, failure
	}
	m := bytes.Clone(raw)
	clear(m[micOffset : micOffset+16])
	h = hmac.New(md5.New, exported)
	h.Write(c.neg)
	h.Write(c.chal)
	h.Write(m)
	if !hmac.Equal(a.MIC, h.Sum(nil)) {
		clear(exported)
		return nil, failure
	}
	c.user, c.domain = user, domain
	return exported, nil
}
func (c *securityContext) Seal(plain []byte) ([]byte, error) {
	if c.leg != 2 || c.session == nil || len(plain) > 64<<10 || c.outSeq == ^uint32(0) {
		return nil, yard.ErrLogonFailure
	}
	ciphertext, signature, next := c.session.EncryptAndSign(plain, plain, c.outSeq)
	c.outSeq = next
	if len(signature) != 16 {
		return nil, yard.ErrLogonFailure
	}
	return append(signature, ciphertext...), nil
}
func (c *securityContext) Unseal(wire []byte) ([]byte, error) {
	if c.leg != 2 || c.session == nil || len(wire) < 16 || len(wire) > 64<<10 || c.inSeq == ^uint32(0) {
		return nil, yard.ErrLogonFailure
	}
	plain := c.session.DecryptOnly(wire[16:])
	next, err := c.session.VerifyMAC(plain, wire[:16], c.inSeq)
	if err != nil {
		clear(plain)
		c.Close()
		return nil, yard.ErrLogonFailure
	}
	c.inSeq = next
	return plain, nil
}
func (c *securityContext) Close() error {
	c.leg = 3
	c.session = nil
	clear(c.exported)
	c.exported = nil
	clear(c.key)
	c.key = nil
	return nil
}
