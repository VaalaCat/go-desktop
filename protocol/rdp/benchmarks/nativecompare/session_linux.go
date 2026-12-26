//go:build linux

package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"runtime/pprof"
	"time"

	"github.com/VaalaCat/go-desktop/backend/x11"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/desktop/engine"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

func sessionEncoding(c *session.Client) string {
	if c.Features().Has(session.FeatureFrameCopy) {
		suffix := ""
		if c.Features().Has(session.FeatureTemporalANS) {
			suffix = "; temporal ANS"
		}
		if os.Getenv("GO_DESKTOP_SESSION_BORROW") == "1" {
			return "Session/lossless BGRA rects (borrowed synchronous client" + suffix + ")"
		}
		return "Session/lossless BGRA rects (immutable client" + suffix + ")"
	}
	if c.Features().Has(session.FeatureFrameGradient) {
		return "Session/lossless BGRA rects (raw/zlib/gradient)"
	}
	return "Session/lossless BGRA rects (raw/zlib)"
}

const sessionFixtureTokenSize = 32

// serveSession uses the same engine/X11 provider and capture cadence as the
// RFB/RDP fixture. It exposes only frames; no cursor/clipboard/input/control
// requests. This is a test-owned loopback stream authenticated by a random
// per-run token, not an example for exposing a plaintext TCP Session server.
func serveSession(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve-session", flag.ContinueOnError)
	port := fs.Int("port", 15995, "loopback fixture")
	fps := fs.Float64("fps", 30, "capture ceiling")
	pinPath := fs.String("pin", "", "test token path")
	trust := fs.Bool("trust-damage", false, "explicit trusted damage")
	coalesce := fs.Bool("coalesce-damage", false, "explicit experimental X11 expensive-damage coalescing")
	if e := fs.Parse(args); e != nil {
		return e
	}
	if *fps <= 0 || *fps > 120 || *port < 1 || *port > 65535 || *pinPath == "" {
		return errors.New("invalid session fixture arguments")
	}
	if path := os.Getenv("GO_DESKTOP_SESSION_CPU_PROFILE"); path != "" {
		f, e := os.Create(path)
		if e != nil {
			return e
		}
		defer f.Close()
		if e = pprof.StartCPUProfile(f); e != nil {
			return e
		}
		defer pprof.StopCPUProfile()
	}
	token := make([]byte, sessionFixtureTokenSize)
	rand.Read(token)
	if e := os.WriteFile(*pinPath, token, 0600); e != nil {
		return e
	}
	eng, e := engine.Open(ctx, x11.NewProvider(x11.Options{FPS: *fps, TrustDamage: *trust, CoalesceExpensiveDamage: *coalesce}), desktop.Spec{})
	if e != nil {
		return e
	}
	defer eng.Close()
	ln, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if e != nil {
		return e
	}
	defer ln.Close()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	log.Printf("Session ready %s", ln.Addr())
	for {
		conn, e := ln.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		e = func() error {
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			defer stop()
			if e := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); e != nil {
				return e
			}
			var got [sessionFixtureTokenSize]byte
			if _, e := io.ReadFull(conn, got[:]); e != nil {
				return e
			}
			if subtle.ConstantTimeCompare(got[:], token) != 1 {
				return errors.New("session fixture authentication rejected")
			}
			if e := conn.SetDeadline(time.Time{}); e != nil {
				return e
			}
			view := eng.Attach(false)
			defer view.Close()
			cfg := session.ServerConfig{TrustedStream: true}
			if os.Getenv("GO_DESKTOP_SESSION_STATS") == "1" {
				cfg.OnFrameStats = func(s session.FrameEncodeStats) {
					p, err := json.Marshal(s)
					if err == nil {
						log.Printf("SESSION_STATS %s", p)
					}
				}
			}
			s := session.NewServer(view, cfg)
			return s.ServeConn(ctx, conn)
		}()
		if e != nil && ctx.Err() == nil {
			log.Print(e)
		}
	}
}

type sessionFrame struct {
	buffer *frame.Buffer
	err    error
}

func connectSession(ctx context.Context, conn net.Conn, tokenPath string) (*session.Client, error) {
	token, e := os.ReadFile(tokenPath)
	if e != nil {
		return nil, e
	}
	if len(token) != sessionFixtureTokenSize {
		return nil, errors.New("invalid session fixture token")
	}
	if e = conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); e != nil {
		return nil, e
	}
	n, e := conn.Write(token)
	if e == nil && n != len(token) {
		e = io.ErrShortWrite
	}
	if e != nil {
		return nil, e
	}
	if e = conn.SetWriteDeadline(time.Time{}); e != nil {
		return nil, e
	}
	c, e := session.Connect(ctx, conn, session.ClientConfig{TrustedStream: true, Requested: session.FeatureFrames, BorrowFrameBuffers: os.Getenv("GO_DESKTOP_SESSION_BORROW") == "1", DisableFrameGradient: os.Getenv("GO_DESKTOP_SESSION_DISABLE_GRADIENT") == "1", DisableFrameCopy: os.Getenv("GO_DESKTOP_SESSION_DISABLE_COPY") == "1"})
	if e != nil {
		return nil, e
	}
	if c.Features()&^(session.FeatureFrameGradient|session.FeatureFrameCopy|session.FeatureFrameFill|session.FeatureFrameSparse|session.FeatureFramePalette|session.FeatureRankPalette|session.FeatureFrameAnchor|session.FeatureTextAtlas|session.FeatureResidualANS|session.FeatureTemporalANS|session.FeatureAnchorSpans|session.FeatureSparseRuns) != session.FeatureFrames {
		c.Close()
		return nil, errors.New("session fixture did not negotiate frames-only")
	}
	return c, nil
}

// Issue a NextFrame before the measurement interval, like an outstanding
// RFB incremental request. Read completes that one credits-based pull; the
// next request is only issued by the common benchmark loop on receipt.
func (v *viewer) requestSession() error {
	if v.sessionPending != nil {
		return errors.New("session frame request already pending")
	}
	ch := make(chan sessionFrame, 1)
	v.sessionPending = ch
	go func() {
		f, e := v.ses.NextFrame(v.sessionCtx)
		ch <- sessionFrame{buffer: f.Buffer, err: e}
	}()
	return nil
}
func (v *viewer) readSession() (*frame.Buffer, error) {
	if v.sessionPending == nil {
		return nil, errors.New("session frame requested without pending credit")
	}
	f := <-v.sessionPending
	v.sessionPending = nil
	return f.buffer, f.err
}
