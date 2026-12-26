package rfb

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestAppleHandshake(t *testing.T) {
	client, _, _ := connectWireFixture(t, "RFB 003.889\n", ClientConfig{})
	if info := client.Info(); info.Width != 3 || info.Height != 1 || info.Name != "X" {
		t.Fatalf("unexpected ServerInit: %+v", info)
	}
}

func TestIndexedServerInit(t *testing.T) {
	format := [16]byte{8, 8, 0, 0}
	client, _, _ := connectWireFixture(t, "RFB 003.008\n", ClientConfig{}, format)
	if got := client.Info().NaturalFormat; got.TrueColor || got.BitsPerPixel != 8 || got.Depth != 8 {
		t.Fatalf("unexpected indexed format: %+v", got)
	}
}

// connectWireFixture simulates a 3x1 peer without using the RFB server encoder.
func connectWireFixture(t *testing.T, banner string, cfg ClientConfig, naturalFormat ...[16]byte) (*Client, net.Conn, []int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	if err := a.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var encodings []int32
	handshake := make(chan error, 1)
	go func() {
		err := func() error {
			if _, err := io.WriteString(a, banner); err != nil {
				return err
			}
			var reply [12]byte
			if _, err := io.ReadFull(a, reply[:]); err != nil || string(reply[:]) != "RFB 003.008\n" {
				return fmt.Errorf("client banner %q: %v", reply, err)
			}
			var selected [1]byte
			if _, err := a.Write([]byte{1, 1}); err != nil {
				return err
			}
			if _, err := io.ReadFull(a, selected[:]); err != nil || selected[0] != 1 {
				return fmt.Errorf("None selection %v: %v", selected, err)
			}
			if _, err := a.Write([]byte{0, 0, 0, 0}); err != nil {
				return err
			}
			if _, err := io.ReadFull(a, selected[:]); err != nil || selected[0] != 1 {
				return fmt.Errorf("ClientInit %v: %v", selected, err)
			}
			init := []byte{0, 3, 0, 1, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0, 0, 0, 0, 1, 'X'}
			if len(naturalFormat) != 0 {
				copy(init[4:20], naturalFormat[0][:])
			}
			if _, err := a.Write(init); err != nil {
				return err
			}
			var setup [24]byte
			if _, err := io.ReadFull(a, setup[:]); err != nil {
				return err
			}
			if setup[0] != 0 || setup[4] != 32 || setup[5] != 24 || setup[7] != 1 || setup[20] != 2 {
				return fmt.Errorf("client did not select true color before SetEncodings: %x", setup)
			}
			encodings = make([]int32, binary.BigEndian.Uint16(setup[22:]))
			return binary.Read(a, binary.BigEndian, encodings)
		}()
		if err != nil {
			a.Close()
		}
		handshake <- err
	}()
	cfg.AllowNone = true
	c, err := Connect(ctx, b, cfg)
	if fixtureErr := <-handshake; fixtureErr != nil {
		t.Fatalf("wire handshake: %v (client: %v)", fixtureErr, err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, a, encodings
}
