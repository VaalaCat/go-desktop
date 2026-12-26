package onvif

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	soapNS       = "http://www.w3.org/2003/05/soap-envelope"
	discoveryNS  = "http://schemas.xmlsoap.org/ws/2005/04/discovery"
	addressingNS = "http://schemas.xmlsoap.org/ws/2004/08/addressing"
	// IPv4Multicast is the explicit WS-Discovery IPv4 target, UDP port 3702.
	IPv4Multicast = "239.255.255.250:3702"
)

// DiscoveryOptions requires an explicit destination (unicast or multicast).
// LocalAddr selects the source IP; Interface optionally selects the outgoing
// multicast interface (and a Zone for scoped IPv6). Supplying a multicast target
// is an explicit opt-in to discovery on that network. No interface enumeration
// or automatic network scans are performed.
//
// Use a timeout to bound discovery. Reaching the normal collection deadline
// returns the matches received so far; cancellation returns ctx.Err().
type DiscoveryOptions struct {
	Target     *net.UDPAddr
	LocalAddr  *net.UDPAddr
	Interface  *net.Interface
	Timeout    time.Duration
	MaxMatches int
}

// Match is an unverified discovery advertisement. Addresses are data only;
// no request is sent to them until the caller explicitly selects a device.
type Match struct {
	Endpoint        string
	XAddrs          []string
	Types           []string // QNames as advertised; prefixes are not canonicalized.
	Scopes          []string
	MetadataVersion uint64
	Peer            net.UDPAddr
}

type discoveryReply struct {
	XMLName xml.Name `xml:"http://www.w3.org/2003/05/soap-envelope Envelope"`
	Header  struct {
		RelatesTo string `xml:"http://schemas.xmlsoap.org/ws/2004/08/addressing RelatesTo"`
		Action    string `xml:"http://schemas.xmlsoap.org/ws/2004/08/addressing Action"`
	} `xml:"http://www.w3.org/2003/05/soap-envelope Header"`
	Body struct {
		ProbeMatches struct {
			Matches []struct {
				Endpoint        string `xml:"EndpointReference>Address"`
				Types           string `xml:"Types"`
				Scopes          string `xml:"Scopes"`
				XAddrs          string `xml:"XAddrs"`
				MetadataVersion uint64
			} `xml:"http://schemas.xmlsoap.org/ws/2005/04/discovery ProbeMatch"`
		} `xml:"http://schemas.xmlsoap.org/ws/2005/04/discovery ProbeMatches"`
	} `xml:"http://www.w3.org/2003/05/soap-envelope Body"`
}

// Discover sends a WS-Discovery Probe without a type filter, covering both
// older NetworkVideoTransmitter and newer Device advertisements. The result
// is bounded, correlated to a fresh MessageID, and deduplicated by endpoint /
// metadata version, merging repeated address advertisements. Discovery itself
// has no authenticity guarantee.
func Discover(ctx context.Context, o DiscoveryOptions) ([]Match, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.Target == nil || o.Target.IP == nil || o.Target.IP.IsUnspecified() || o.Target.Port < 1 || o.Target.Port > 65535 {
		return nil, errors.New("onvif: explicit discovery target required")
	}
	if o.Timeout == 0 {
		o.Timeout = 2 * time.Second
	}
	if o.Timeout <= 0 || o.Timeout > time.Minute {
		return nil, errors.New("onvif: invalid discovery timeout")
	}
	if o.MaxMatches == 0 {
		o.MaxMatches = 128
	}
	if o.MaxMatches < 1 || o.MaxMatches > 1024 {
		return nil, errors.New("onvif: invalid discovery result limit")
	}
	network := "udp6"
	if o.Target.IP.To4() != nil {
		network = "udp4"
	}
	target := *o.Target
	conn, err := net.ListenUDP(network, o.LocalAddr)
	if err != nil {
		return nil, fmt.Errorf("onvif: bind discovery socket: %w", err)
	}
	defer conn.Close()
	if o.Interface != nil && !target.IP.IsMulticast() {
		return nil, errors.New("onvif: interface selection is for multicast targets; use local address for unicast")
	}
	if target.IP.IsMulticast() {
		if network == "udp4" {
			p := ipv4.NewPacketConn(conn)
			if err = p.SetMulticastTTL(1); err != nil {
				return nil, fmt.Errorf("onvif: set link-local multicast TTL: %w", err)
			}
			if o.Interface != nil {
				err = p.SetMulticastInterface(o.Interface)
			}
		} else {
			p := ipv6.NewPacketConn(conn)
			if err = p.SetMulticastHopLimit(1); err != nil {
				return nil, fmt.Errorf("onvif: set link-local multicast hop limit: %w", err)
			}
			if o.Interface != nil {
				err = p.SetMulticastInterface(o.Interface)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("onvif: select discovery multicast interface: %w", err)
		}
	}

	id := messageID()
	probe := []byte(fmt.Sprintf(`<s:Envelope xmlns:s="%s" xmlns:a="%s" xmlns:d="%s"><s:Header><a:Action>%s/Probe</a:Action><a:MessageID>%s</a:MessageID><a:To>urn:schemas-xmlsoap-org:ws:2005:04:discovery</a:To></s:Header><s:Body><d:Probe/></s:Body></s:Envelope>`, soapNS, addressingNS, discoveryNS, discoveryNS, id))
	deadline := time.Now().Add(o.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err = conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	// WS-Discovery UDP reliability: retransmit the *same* ID after 100ms
	// and 300ms, stopping at the deadline. No goroutine/socket is retained.
	var out []Match
	seen := make(map[string]int)
	buf := make([]byte, 65536)
	next := time.Now()
	attempt := 0
	for datagrams := 0; datagrams < 4096 && len(out) < o.MaxMatches; {
		if err = ctx.Err(); err != nil {
			return out, err
		}
		now := time.Now()
		if !now.Before(deadline) {
			break
		}
		if attempt < 3 && !now.Before(next) {
			if _, err = conn.WriteToUDP(probe, &target); err != nil {
				if ctx.Err() != nil {
					return out, ctx.Err()
				}
				return out, fmt.Errorf("onvif: send discovery probe: %w", err)
			}
			attempt++
			next = now.Add(time.Duration(attempt) * 100 * time.Millisecond)
		}
		readUntil := deadline
		if attempt < 3 && next.Before(readUntil) {
			readUntil = next
		}
		if err = conn.SetReadDeadline(readUntil); err != nil {
			return out, err
		}
		n, peer, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return out, fmt.Errorf("onvif: receive discovery response: %w", err)
		}
		datagrams++
		// Unicast response must originate from selected host; port may vary.
		if !target.IP.IsMulticast() && !target.IP.Equal(peer.IP) {
			continue
		}
		var reply discoveryReply
		if xml.Unmarshal(buf[:n], &reply) != nil || strings.TrimSpace(reply.Header.RelatesTo) != id || strings.TrimSpace(reply.Header.Action) != discoveryNS+"/ProbeMatches" {
			continue
		}
		for _, raw := range reply.Body.ProbeMatches.Matches {
			m := Match{Endpoint: strings.TrimSpace(raw.Endpoint), Types: strings.Fields(raw.Types), Scopes: strings.Fields(raw.Scopes), MetadataVersion: raw.MetadataVersion, Peer: *peer}
			// Only absolute HTTP(S) device endpoints without userinfo are
			// exposed; other URIs are irrelevant to the ONVIF SOAP client.
			for _, v := range strings.Fields(raw.XAddrs) {
				if _, e := parseEndpoint(v); e == nil {
					m.XAddrs = appendUnique(m.XAddrs, v)
				}
			}
			if m.Endpoint == "" || len(m.Endpoint) > 1024 || len(m.XAddrs) == 0 {
				continue
			}
			if i, ok := seen[m.Endpoint]; ok {
				if m.MetadataVersion < out[i].MetadataVersion {
					continue
				}
				if m.MetadataVersion > out[i].MetadataVersion {
					out[i] = m
					continue
				}
				out[i].XAddrs = appendUnique(out[i].XAddrs, m.XAddrs...)
				continue
			}
			seen[m.Endpoint] = len(out)
			out = append(out, m)
			if len(out) == o.MaxMatches {
				break
			}
		}
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	return out, nil
}

func messageID() string {
	var b [16]byte
	// crypto/rand.Read guarantees a fully populated buffer or process failure.
	rand.Read(b[:])
	b[6] = (b[6] & 15) | 0x40
	b[8] = (b[8] & 63) | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func appendUnique(s []string, vals ...string) []string {
	for _, v := range vals {
		found := false
		for _, x := range s {
			if x == v {
				found = true
				break
			}
		}
		if !found && len(s) < 64 {
			s = append(s, v)
		}
	}
	return s
}
