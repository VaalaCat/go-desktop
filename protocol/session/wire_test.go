package session

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

func TestSessionHello(t *testing.T) {
	want := negotiation{features: FeatureFrames | FeatureResize, pixels: 32768, limit: 65536}
	b := normalized(want.features, want.pixels, want.limit).marshal()
	if len(b) != 48 {
		t.Fatalf("Hello length = %d, want 48", len(b))
	}
	if magic, version := string(b[:4]), binary.BigEndian.Uint32(b[4:8]); magic != "GDS1" || version != 1 {
		t.Fatalf("Hello signature and version = %q, %d, want GDS1, 1", magic, version)
	}
	if high := b[8:32]; !bytes.Equal(high, make([]byte, 24)) {
		t.Fatalf("Hello high feature bits = %x, want zero", high)
	}
	if low := binary.BigEndian.Uint64(b[32:40]); low != 0x100000001 {
		t.Fatalf("Hello low feature bits = %#x, want 0x100000001", low)
	}
	if pixels, limit := binary.BigEndian.Uint32(b[40:44]), binary.BigEndian.Uint32(b[44:48]); pixels != 32768 || limit != 65536 {
		t.Fatalf("Hello limits = %d pixels, %d bytes, want 32768 pixels, 65536 bytes", pixels, limit)
	}

	t.Run("ignores high feature bits", func(t *testing.T) {
		hello := bytes.Clone(b)
		copy(hello[8:32], bytes.Repeat([]byte{0xff}, 24))
		got, err := parseHello(hello)
		if err != nil || got != want {
			t.Fatalf("parseHello = %+v, %v, want %+v", got, err, want)
		}
	})

	t.Run("rejects 20-byte hello", func(t *testing.T) {
		old := make([]byte, 20)
		copy(old, "GDS1")
		binary.BigEndian.PutUint32(old[4:8], 1)
		binary.BigEndian.PutUint32(old[8:12], 1)
		binary.BigEndian.PutUint32(old[12:16], 32768)
		binary.BigEndian.PutUint32(old[16:20], 65536)
		if _, err := parseHello(old); !errors.Is(err, ErrProtocol) {
			t.Fatalf("parseHello = %v, want %v", err, ErrProtocol)
		}
	})

	for _, tc := range []struct {
		name   string
		offset int
		value  uint32
	}{
		{"wrong version", 4, 2},
		{"zero pixels", 40, 0},
		{"too many pixels", 40, frame.DefaultMaxPixels + 1},
		{"payload limit too low", 44, 1023},
		{"payload limit too high", 44, MaxPayloadBytes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hello := bytes.Clone(b)
			binary.BigEndian.PutUint32(hello[tc.offset:tc.offset+4], tc.value)
			if _, err := parseHello(hello); !errors.Is(err, ErrProtocol) {
				t.Fatalf("parseHello = %v, want %v", err, ErrProtocol)
			}
		})
	}

	t.Run("negotiates the feature intersection", func(t *testing.T) {
		buf, err := frame.New(1, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		source, err := memory.New(buf)
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		serverConn, clientConn := net.Pipe()
		defer clientConn.Close()
		done := make(chan error, 1)
		server := NewServer(source, ServerConfig{TrustedStream: true, AllowInput: true})
		go func() { done <- server.ServeConn(ctx, serverConn) }()
		// The server offers frames and input; the client requests input and resize.
		client, err := Connect(ctx, clientConn, ClientConfig{TrustedStream: true, Requested: FeatureInput | FeatureResize})
		if err != nil {
			t.Fatal(err)
		}
		got := client.Features()
		client.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("server did not shut down")
		}
		if got != FeatureInput {
			t.Fatalf("negotiated features = %#x, want %#x", got, FeatureInput)
		}
	})
}

type countingMessageWriter struct {
	io.ReadWriteCloser
	writes [][]byte
}

func (w *countingMessageWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, bytes.Clone(p))
	return len(p), nil
}

func TestSessionSmallMessageWrites(t *testing.T) {
	key, err := jsonBody(desktop.Event{Kind: desktop.Key, Keysym: 65, Down: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		body   []byte
		writes int
	}{
		{"key", key, 1}, {"empty", nil, 1},
		{"4096 bytes", bytes.Repeat([]byte{23}, 4096), 1},
		{"4097 bytes", bytes.Repeat([]byte{42}, 4097), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &countingMessageWriter{}
			s := &stream{ReadWriteCloser: w, limit: MaxControlBytes}
			if err := s.send(input, 0x1234, tc.body); err != nil {
				t.Fatal(err)
			}
			if len(w.writes) != tc.writes {
				t.Fatalf("writes = %d, want %d", len(w.writes), tc.writes)
			}
			header := []byte{18, 0, 0, 0, 0, 0, 0x12, 0x34, 0, 0, 0, 0}
			binary.BigEndian.PutUint32(header[8:], uint32(len(tc.body)))
			if tc.writes == 2 && (!bytes.Equal(w.writes[0], header) || !bytes.Equal(w.writes[1], tc.body)) {
				t.Fatal("large message was not split at its header")
			}
			if !bytes.Equal(bytes.Join(w.writes, nil), append(header, tc.body...)) {
				t.Fatal("wire format changed")
			}
		})
	}
}
