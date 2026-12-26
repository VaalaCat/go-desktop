// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause

package rdp

// This file implements the server side of CredSSP ([MS-CSSP]), which RDP
// calls Network Level Authentication (NLA). CredSSP runs inside the TLS
// connection before any RDP traffic. It authenticates the client with an
// SSPI-style security package (SPNEGO/NTLM/Kerberos, supplied by an
// Authenticator), binds the authentication to the server's TLS public
// key, and finally delivers the user's credentials encrypted with the
// negotiated session key.

import (
	"bufio"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	upstream "github.com/tailscale/yardparty/rdp"
	"io"
	"unicode/utf16"
)

type Authenticator = upstream.Authenticator
type SecurityContext = upstream.SecurityContext

var ErrLogonFailure = upstream.ErrLogonFailure

// NTSTATUS codes reported to the client in TSRequest.errorCode.
const (
	statusLogonFailure = 0xC000006D
	statusAccessDenied = 0xC0000022
)

// tsRequest is the CredSSP TSRequest message.
type tsRequest struct {
	Version     int         `asn1:"explicit,tag:0"`
	NegoTokens  []negoToken `asn1:"optional,explicit,tag:1"`
	AuthInfo    []byte      `asn1:"optional,explicit,tag:2"`
	PubKeyAuth  []byte      `asn1:"optional,explicit,tag:3"`
	ErrorCode   int64       `asn1:"optional,explicit,tag:4"`
	ClientNonce []byte      `asn1:"optional,explicit,tag:5"`
}

type negoToken struct {
	Token []byte `asn1:"explicit,tag:0"`
}

type tsCredentials struct {
	CredType    int    `asn1:"explicit,tag:0"`
	Credentials []byte `asn1:"explicit,tag:1"`
}

type tsPasswordCreds struct {
	Domain   []byte `asn1:"explicit,tag:0"`
	User     []byte `asn1:"explicit,tag:1"`
	Password []byte `asn1:"explicit,tag:2"`
}

// maxCredSSPVersion is the highest CredSSP version the server speaks.
const maxCredSSPVersion = 6

// readDER reads one DER-encoded SEQUENCE from br.
func readDER(br *bufio.Reader) ([]byte, error) {
	hdr := make([]byte, 2, 6)
	if _, err := io.ReadFull(br, hdr); err != nil {
		return nil, err
	}
	if hdr[0] != 0x30 {
		return nil, fmt.Errorf("credssp: expected SEQUENCE, got tag %#x", hdr[0])
	}
	n := int(hdr[1])
	if n&0x80 != 0 {
		nb := n & 0x7F
		if nb == 0 || nb > 3 {
			return nil, fmt.Errorf("credssp: bad length")
		}
		lb := make([]byte, nb)
		if _, err := io.ReadFull(br, lb); err != nil {
			return nil, err
		}
		hdr = append(hdr, lb...)
		n = 0
		for _, b := range lb {
			n = n<<8 | int(b)
		}
	}
	if n > 64<<10 {
		return nil, fmt.Errorf("credssp: message too large (%d bytes)", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(br, body); err != nil {
		return nil, err
	}
	return append(hdr, body...), nil
}

func readTSRequest(br *bufio.Reader) (*tsRequest, error) {
	b, err := readDER(br)
	if err != nil {
		return nil, err
	}
	var req tsRequest
	rest, err := asn1.Unmarshal(b, &req)
	if err != nil {
		return nil, fmt.Errorf("credssp: bad TSRequest: %w", err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("credssp: trailing data after TSRequest")
	}
	return &req, nil
}

// subjectPublicKey returns the subjectPublicKey bits of a DER
// certificate, which CredSSP binds to the authentication.
func subjectPublicKey(certDER []byte) ([]byte, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, err
	}
	var spki struct {
		Algorithm asn1.RawValue
		PublicKey asn1.BitString
	}
	if _, err := asn1.Unmarshal(cert.RawSubjectPublicKeyInfo, &spki); err != nil {
		return nil, err
	}
	return spki.PublicKey.Bytes, nil
}

func bindingHash(magic string, nonce, pubKey []byte) []byte {
	h := sha256.New()
	h.Write([]byte(magic))
	h.Write([]byte{0})
	h.Write(nonce)
	h.Write(pubKey)
	return h.Sum(nil)
}

// nlaResult is the outcome of a successful CredSSP exchange.
type nlaResult struct {
	ctx      SecurityContext
	domain   string
	user     string
	password string
}

// credSSP runs the server side of CredSSP over rw (the TLS connection).
// pubKey is the server certificate's subjectPublicKey.
func credSSP(br *bufio.Reader, w io.Writer, auth Authenticator, pubKey []byte, vlogf func(string, ...any)) (res *nlaResult, err error) {
	ctx, err := auth.NewContext()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			ctx.Close()
		}
	}()
	version := maxCredSSPVersion
	send := func(r *tsRequest) error {
		r.Version = version
		b, err := asn1.Marshal(*r)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}
	fail := func(code uint32, err error) (*nlaResult, error) {
		if version >= 3 {
			send(&tsRequest{ErrorCode: int64(int32(code))})
		}
		return nil, err
	}

	// Authentication token exchange. The client's final token arrives
	// together with its pubKeyAuth.
	var req *tsRequest
	for rounds := 0; ; rounds++ {
		if rounds >= 8 {
			return nil, errors.New("credssp: too many negotiation rounds")
		}
		req, err = readTSRequest(br)
		if err != nil {
			return nil, err
		}
		// Only patched CredSSP (v5+) uses nonce-bound certificate
		// authentication. Refuse older vulnerable protocols.
		if req.Version < 5 || req.ErrorCode != 0 || len(req.AuthInfo) != 0 {
			return nil, errors.New("credssp: modern version and authentication token required")
		}
		version = min(version, req.Version)
		if len(req.NegoTokens) != 1 {
			return nil, fmt.Errorf("credssp: client sent no authentication token")
		}
		out, done, err := ctx.Accept(req.NegoTokens[0].Token)
		if err != nil {
			code := uint32(statusAccessDenied)
			if errors.Is(err, ErrLogonFailure) {
				code = statusLogonFailure
			}
			return fail(code, fmt.Errorf("credssp: authentication failed: %w", err))
		}
		if done {
			req.NegoTokens = nil
			if len(out) > 0 {
				req.NegoTokens = []negoToken{{out}}
			}
			break
		}
		if err := send(&tsRequest{NegoTokens: []negoToken{{out}}}); err != nil {
			return nil, err
		}
	}
	vlogf("credssp: authenticated (client version %d)", version)

	// Public key binding: verify the client saw our TLS key (no MITM),
	// then prove we hold the session key too.
	if len(req.PubKeyAuth) == 0 || len(req.ClientNonce) != 32 {
		return nil, fmt.Errorf("credssp: client sent no pubKeyAuth")
	}
	got, err := ctx.Unseal(req.PubKeyAuth)
	if err != nil {
		return nil, fmt.Errorf("credssp: decrypting pubKeyAuth: %w", err)
	}
	want := bindingHash("CredSSP Client-To-Server Binding Hash", req.ClientNonce, pubKey)
	reply := bindingHash("CredSSP Server-To-Client Binding Hash", req.ClientNonce, pubKey)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return nil, fmt.Errorf("credssp: public key binding mismatch (possible MITM)")
	}
	sealed, err := ctx.Seal(reply)
	if err != nil {
		return nil, err
	}
	if err := send(&tsRequest{NegoTokens: req.NegoTokens, PubKeyAuth: sealed}); err != nil {
		return nil, err
	}

	// The client now sends its credentials.
	req, err = readTSRequest(br)
	if err != nil {
		return nil, err
	}
	if req.Version < 5 || req.ErrorCode != 0 || len(req.AuthInfo) == 0 || len(req.NegoTokens) != 0 || len(req.PubKeyAuth) != 0 {
		return nil, fmt.Errorf("credssp: client sent no authInfo")
	}
	plain, err := ctx.Unseal(req.AuthInfo)
	if err != nil {
		return nil, fmt.Errorf("credssp: decrypting authInfo: %w", err)
	}
	defer clear(plain)
	var creds tsCredentials
	if rest, err := asn1.Unmarshal(plain, &creds); err != nil || len(rest) != 0 {
		return nil, fmt.Errorf("credssp: bad TSCredentials: %w", err)
	}
	res = &nlaResult{ctx: ctx}
	if creds.CredType == 1 { // password credentials
		var pc tsPasswordCreds
		if rest, err := asn1.Unmarshal(creds.Credentials, &pc); err != nil || len(rest) != 0 {
			return nil, fmt.Errorf("credssp: bad TSPasswordCreds: %w", err)
		}
		res.domain, err = decodeDelegatedString(pc.Domain)
		if err != nil {
			return nil, err
		}
		res.user, err = decodeDelegatedString(pc.User)
		if err != nil {
			return nil, err
		}
		res.password, err = decodeDelegatedString(pc.Password)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, errors.New("credssp: unsupported delegated credentials")
	}
	if identity, ok := ctx.(interface{ Identity() (string, string) }); ok {
		domain, user := identity.Identity()
		if domain != res.domain || user != res.user {
			return nil, ErrLogonFailure
		}
	}
	return res, nil
}

// Delegated TSPasswordCreds fields are UTF-16LE strings. Some clients include
// a conventional final NUL; never truncate embedded NULs or silently replace
// malformed surrogate pairs, which could alias an authenticated identity.
func decodeDelegatedString(b []byte) (string, error) {
	if len(b)%2 != 0 || len(b) > 2048 {
		return "", errors.New("credssp: malformed credential string")
	}
	if len(b) >= 2 && binary.LittleEndian.Uint16(b[len(b)-2:]) == 0 {
		b = b[:len(b)-2]
	}
	u := make([]uint16, len(b)/2)
	defer clear(u)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
		if u[i] == 0 {
			return "", errors.New("credssp: embedded NUL")
		}
	}
	for i := 0; i < len(u); i++ {
		if u[i] >= 0xd800 && u[i] <= 0xdbff {
			if i+1 >= len(u) || u[i+1] < 0xdc00 || u[i+1] > 0xdfff {
				return "", errors.New("credssp: malformed UTF-16")
			}
			i++
		} else if u[i] >= 0xdc00 && u[i] <= 0xdfff {
			return "", errors.New("credssp: malformed UTF-16")
		}
	}
	return string(utf16.Decode(u)), nil
}
