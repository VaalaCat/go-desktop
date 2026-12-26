//go:build linux && !android

package wayland

import (
	"context"
	"errors"
	"fmt"
	"image"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
)

func TestOutputManagementWire(t *testing.T) {
	for _, outcome := range []string{"success", "success-v4", "failed", "stale", "unconfirmed"} {
		t.Run(outcome, func(t *testing.T) {
			client, server, reader := socketWires(t)
			v4 := outcome == "success-v4"
			success := outcome == "success" || v4
			version := uint32(2)
			if v4 {
				version = 4
			}
			const head = uint32(0xff000001)
			const mode1 = uint32(0xff000002)
			const mode2 = uint32(0xff000003)
			const off = uint32(0xff000004)
			result := make(chan error, 1)
			go func() {
				result <- func() error {
					recv := reader.recv
					send := server.send
					bind, e := recv()
					if e != nil {
						return e
					}
					if bind.id != 2 || bind.op != 0 {
						return fmt.Errorf("expected registry bind")
					}
					manager, _ := bind.body.u(len(bind.body)/4 - 1)
					for _, ev := range []event{
						{manager, 0, words(head)}, {head, 0, stringArg("HEADLESS-1")}, {head, 3, words(mode1)}, {mode1, 0, words(320, 240)}, {mode1, 1, words(60000)}, {mode1, 2, nil},
						{head, 3, words(mode2)}, {mode2, 0, words(640, 480)}, {mode2, 1, words(60000)}, {head, 4, words(1)}, {head, 5, words(mode1)}, {head, 6, words(10, 20)}, {head, 7, words(0)}, {head, 8, words(256)},
						{manager, 0, words(off)}, {off, 0, stringArg("OFF")}, {off, 4, words(0)},
					} {
						if e = send(ev.id, ev.op, ev.body); e != nil {
							return e
						}
					}
					if v4 {
						if e = send(head, 13, words(1)); e != nil {
							return e
						}
					}
					if e = send(manager, 1, words(42)); e != nil {
						return e
					}
					for _, op := range []uint16{3, 2} {
						req, e := recv()
						if e != nil {
							return e
						}
						config, _ := req.body.u(0)
						serial, _ := req.body.u(1)
						if req.id != manager || req.op != 0 || serial != 42 {
							return fmt.Errorf("bad create_configuration")
						}
						seenOff, seenHead := false, false
						for i := 0; i < 2; i++ {
							req, e = recv()
							if e != nil {
								return e
							}
							if req.id != config {
								return fmt.Errorf("config object mismatch")
							}
							if req.op == 1 {
								v, _ := req.body.u(0)
								if v != off {
									return fmt.Errorf("disabled wrong head")
								}
								seenOff = true
								continue
							}
							ch, _ := req.body.u(0)
							v, _ := req.body.u(1)
							if req.op != 0 || v != head {
								return fmt.Errorf("enabled wrong head")
							}
							seenHead = true
							for _, exp := range []struct {
								op   uint16
								body message
							}{{0, words(mode2)}, {2, words(10, 20)}, {3, words(0)}, {4, words(256)}} {
								req, e = recv()
								if e != nil {
									return e
								}
								if req.id != ch || req.op != exp.op || string(req.body) != string(exp.body) {
									return fmt.Errorf("wrong head property %+v", req)
								}
							}
							if v4 {
								req, e = recv()
								if e != nil {
									return e
								}
								if req.id != ch || req.op != 5 || string(req.body) != string(words(1)) {
									return fmt.Errorf("lost adaptive sync")
								}
							}
						}
						if !seenOff || !seenHead {
							return fmt.Errorf("incomplete config")
						}
						req, e = recv()
						if e != nil {
							return e
						}
						if req.id != config || req.op != op {
							return fmt.Errorf("wrong test/apply order")
						}
						response := uint16(0)
						if outcome == "failed" {
							response = 1
						}
						if e = send(config, response, nil); e != nil {
							return e
						}
						if op == 3 && outcome == "stale" {
							if e = send(manager, 1, words(43)); e != nil {
								return e
							}
						}
						if op == 2 && success {
							if e = send(head, 5, words(mode2)); e != nil {
								return e
							}
							if e = send(manager, 1, words(43)); e != nil {
								return e
							}
						}
						req, e = recv()
						if e != nil {
							return e
						}
						if req.id != config || req.op != 4 {
							return fmt.Errorf("missing config destroy")
						}
						if outcome == "failed" {
							return nil
						}
						req, e = recv()
						if e != nil {
							return e
						}
						cb, _ := req.body.u(0)
						if req.id != 1 || req.op != 0 {
							return fmt.Errorf("missing sync")
						}
						if e = send(cb, 0, words(1)); e != nil {
							return e
						}
						if outcome == "stale" {
							return nil
						}
					}
					return nil
				}()
			}()
			r := &registry{wire: client, id: 2, globals: map[string][]global{outputManagerIface: {{name: 7, version: version}}}, outputs: map[uint32]*output{3: {id: 3, global: 5, name: "HEADLESS-1", size: image.Pt(320, 240), scale: 1}}}
			client.next = 4
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			c, e := readOutputConfig(ctx, r, time.Second)
			if e != nil {
				t.Fatal(e)
			}
			h, e := c.find("5")
			if e != nil {
				t.Fatal(e)
			}
			modes := c.list(h)
			if len(modes) != 2 || !modes[0].Current || !modes[0].Preferred || modes[1].PixelSize != image.Pt(640, 480) {
				t.Fatalf("bad enumeration: %+v", modes)
			}
			if e = c.setMode("5", "arbitrary", 1000000); !errors.Is(e, desktop.ErrDisplayModeUnavailable) {
				t.Fatal(e)
			}
			e = c.setMode("5", modes[1].ID, 1000000)
			if success && e != nil || !success && e == nil {
				t.Fatalf("%s: %v", outcome, e)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestOutputModeRequiresExplicitOptIn(t *testing.T) {
	if err := NewProvider(Options{}).SetDisplayMode(context.Background(), "5", "mode"); !errors.Is(err, desktop.ErrUnsupportedDisplayMode) {
		t.Fatal(err)
	}
}
