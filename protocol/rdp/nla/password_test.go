package nla

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	"github.com/oiweiwei/go-msrpc/ssp/credential"
	"github.com/oiweiwei/go-msrpc/ssp/ntlm"
)

const password = "test-only-secret-12345"

func exchange(t *testing.T) (*PasswordAuthenticator, *securityContext, *ntlm.Authentifier, []byte) {
	t.Helper()
	a, err := NewPasswordAuthenticator("demo", "", password)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	raw, err := a.NewContext()
	if err != nil {
		t.Fatal(err)
	}
	c := raw.(*securityContext)
	t.Cleanup(func() { c.Close() })
	cfg := ntlm.NewConfig()
	cfg.Integrity, cfg.Confidentiality = true, true
	cfg.Version = ntlm.DefaultVersion
	cfg.Credential = credential.NewFromPassword("demo", password)
	cl := &ntlm.Authentifier{Config: cfg}
	ctx := context.Background()
	neg, err := cl.Negotiate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	challenge, done, err := c.Accept(neg)
	if err != nil || done {
		t.Fatal("challenge failed", err)
	}
	auth, err := cl.Authenticate(ctx, challenge)
	if err != nil {
		t.Fatal(err)
	}
	return a, c, cl, auth
}
func TestProofAndMICMutationRejected(t *testing.T) {
	for _, kind := range []string{"proof", "mic", "missing-mic", "flags", "offset"} {
		t.Run(kind, func(t *testing.T) {
			_, c, _, msg := exchange(t)
			switch kind {
			case "proof":
				msg[binary.LittleEndian.Uint32(msg[24:28])] ^= 1
			case "mic":
				msg[72] ^= 1
			case "missing-mic":
				clear(msg[72:88])
			case "flags":
				msg[60] &^= 0x10
			case "offset":
				binary.LittleEndian.PutUint32(msg[24:28], 0xffffffff)
			}
			if _, done, err := c.Accept(msg); err == nil || done {
				t.Fatal("tampered authentication accepted")
			}
			if _, _, err := c.Accept(msg); err == nil {
				t.Fatal("failed context reusable")
			}
		})
	}
}
func wrap(t *testing.T, c *ntlm.Authentifier, plain []byte) []byte {
	t.Helper()
	ctx := context.Background()
	checksum, err := c.MakeOutboundChecksum(ctx, [][]byte{plain})
	if err != nil {
		t.Fatal(err)
	}
	b := bytes.Clone(plain)
	if err = c.ApplyOutboundCipher(ctx, b); err != nil {
		t.Fatal(err)
	}
	sig, err := c.MakeOutboundSignature(ctx, checksum)
	if err != nil {
		t.Fatal(err)
	}
	return append(sig, b...)
}
func TestReplayAndTamperedSealedDataRejected(t *testing.T) {
	t.Run("authentication replay to fresh challenge", func(t *testing.T) {
		a, c, _, msg := exchange(t)
		if _, done, err := c.Accept(msg); err != nil || !done {
			t.Fatal("auth", err)
		}
		raw, err := a.NewContext()
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if _, _, err = raw.Accept(c.neg); err != nil {
			t.Fatal(err)
		}
		if _, done, err := raw.Accept(msg); err == nil || done {
			t.Fatal("replayed authentication succeeded")
		}
	})
	for _, kind := range []string{"replay", "integrity"} {
		t.Run(kind, func(t *testing.T) {
			_, c, cl, msg := exchange(t)
			if _, done, err := c.Accept(msg); err != nil || !done {
				t.Fatal("auth", err)
			}
			plain := []byte("credential test message")
			packet := wrap(t, cl, plain)
			if kind == "replay" {
				got, err := c.Unseal(packet)
				if err != nil || !bytes.Equal(got, plain) {
					t.Fatal("valid sealed message", err)
				}
			} else {
				packet[len(packet)-1] ^= 1
			}
			if _, err := c.Unseal(packet); err == nil {
				t.Fatal("replay or mutation accepted")
			}
			if _, err := c.Unseal(wrap(t, cl, plain)); err == nil {
				t.Fatal("failed state not closed")
			}
		})
	}
}
