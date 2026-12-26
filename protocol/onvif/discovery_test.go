package onvif

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestDiscoveryUDP(t *testing.T) {
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	defer func() { _ = listener.SetDeadline(time.Now()) }()
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 8192)
		n, p, e := listener.ReadFromUDP(buf)
		if e != nil {
			done <- e
			return
		}
		var msg struct{ Header struct{ MessageID string } }
		if e = xml.Unmarshal(buf[:n], &msg); e != nil {
			done <- e
			return
		}
		id := msg.Header.MessageID
		if id == "" {
			done <- errors.New("no MessageID")
			return
		}
		send := func(rel, endpoint, xaddrs string, version uint64) error {
			body := fmt.Sprintf(`<s:Envelope xmlns:s="%s" xmlns:a="%s" xmlns:d="%s"><s:Header><a:RelatesTo>%s</a:RelatesTo><a:Action>%s/ProbeMatches</a:Action></s:Header><s:Body><d:ProbeMatches><d:ProbeMatch><a:EndpointReference><a:Address>%s</a:Address></a:EndpointReference><d:Types>dn:NetworkVideoTransmitter</d:Types><d:Scopes>onvif://www.onvif.org/type/video_encoder</d:Scopes><d:XAddrs>%s</d:XAddrs><d:MetadataVersion>%d</d:MetadataVersion></d:ProbeMatch></d:ProbeMatches></s:Body></s:Envelope>`, soapNS, addressingNS, discoveryNS, rel, discoveryNS, endpoint, xaddrs, version)
			_, e := listener.WriteToUDP([]byte(body), p)
			return e
		}
		for _, m := range []struct {
			id, addr, uri string
			version       uint64
		}{
			{"unrelated", "urn:uuid:bad", "http://127.0.0.1/invalid", 1},
			{id, "urn:uuid:one", "http://127.0.0.1/one", 1},
			{id, "urn:uuid:one", "http://127.0.0.1/one http://127.0.0.1/two", 1},
			{id, "urn:uuid:two", "http://user:pass@127.0.0.1/no", 1},
		} {
			if e = send(m.id, m.addr, m.uri, m.version); e != nil {
				done <- e
				return
			}
		}
		done <- nil
	}()
	result, err := Discover(context.Background(), DiscoveryOptions{Target: listener.LocalAddr().(*net.UDPAddr), LocalAddr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, Timeout: 250 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0].Endpoint != "urn:uuid:one" || len(result[0].XAddrs) != 2 || result[0].MetadataVersion != 1 || len(result[0].Types) != 1 {
		t.Fatalf("unexpected matches %+v", result)
	}
}
func TestDiscoveryRequiresTargetAndCancellation(t *testing.T) {
	if _, err := Discover(context.Background(), DiscoveryOptions{}); err == nil {
		t.Fatal("automatic scanning allowed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Discover(ctx, DiscoveryOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
