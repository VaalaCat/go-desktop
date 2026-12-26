package onvif

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

type Version struct{ Major, Minor int }

// Service is a device advertisement, not an automatically trusted origin.
type Service struct {
	Namespace string
	XAddr     string
	Version   Version
}

// Services enumerates modern service endpoints (including Media2).
func (c *Client) Services(ctx context.Context) ([]Service, error) {
	var response struct {
		Services []struct {
			Namespace string
			XAddr     string
			Version   Version
		} `xml:"Service"`
	}
	if err := c.call(ctx, c.device, DeviceNamespace, "GetServices", `<t:IncludeCapability>false</t:IncludeCapability>`, &response); err != nil {
		return nil, err
	}
	out := make([]Service, 0, len(response.Services))
	for _, s := range response.Services {
		if _, err := parseEndpoint(strings.TrimSpace(s.XAddr)); err != nil || strings.TrimSpace(s.Namespace) == "" {
			continue
		}
		out = append(out, Service{Namespace: strings.TrimSpace(s.Namespace), XAddr: strings.TrimSpace(s.XAddr), Version: s.Version})
	}
	return out, nil
}

// Capabilities is the useful legacy GetCapabilities subset. Service inventory
// should generally use Services instead; absent flags are represented by nil.
type Capabilities struct {
	MediaXAddr                       string
	RTPMulticast, RTPTCP, RTPRTSPTCP *bool
}

func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	var response struct {
		Capabilities struct {
			Media struct {
				XAddr                 string
				StreamingCapabilities struct {
					RTPMulticast *bool `xml:"RTPMulticast"`
					RTPTCP       *bool `xml:"RTP_TCP"`
					RTPRTSPTCP   *bool `xml:"RTP_RTSP_TCP"`
				}
			}
		}
	}
	if err := c.call(ctx, c.device, DeviceNamespace, "GetCapabilities", `<t:Category>All</t:Category>`, &response); err != nil {
		return Capabilities{}, err
	}
	m := response.Capabilities.Media
	addr := strings.TrimSpace(m.XAddr)
	if addr != "" {
		if _, err := parseEndpoint(addr); err != nil {
			return Capabilities{}, ErrInvalidResponse
		}
	}
	return Capabilities{MediaXAddr: addr, RTPMulticast: m.StreamingCapabilities.RTPMulticast, RTPTCP: m.StreamingCapabilities.RTPTCP, RTPRTSPTCP: m.StreamingCapabilities.RTPRTSPTCP}, nil
}

// Media binds one explicitly selected advertised service to the existing
// device trust boundary. Use MediaNamespace for legacy GetCapabilities XAddr.
func (c *Client) Media(s Service) (*MediaClient, error) {
	if s.Namespace != MediaNamespace && s.Namespace != Media2Namespace {
		return nil, errors.New("onvif: not a supported media service")
	}
	u, err := c.checkEndpoint(s.XAddr)
	if err != nil {
		return nil, err
	}
	return &MediaClient{client: c, endpoint: u, namespace: s.Namespace}, nil
}

// MediaClient performs read-only Media or Media2 operations.
type MediaClient struct {
	client    *Client
	endpoint  *url.URL
	namespace string
}

type VideoEncoder struct {
	Token       string `xml:"token,attr"`
	Name        string
	Encoding    string // H264, H265, JPEG, etc. Capability, not a decoding guarantee.
	Resolution  struct{ Width, Height int }
	RateControl struct {
		FrameRateLimit   float64
		EncodingInterval int
		BitrateLimit     int
	}
}

type Profile struct {
	Token        string
	Name         string
	Fixed        *bool
	VideoEncoder *VideoEncoder
}

// Profiles returns media profiles, optionally including encoder metadata.
// For Media2 we explicitly request all configuration information.
func (m *MediaClient) Profiles(ctx context.Context) ([]Profile, error) {
	var response struct {
		Profiles []struct {
			Token          string `xml:"token,attr"`
			Name           string
			Fixed          *bool         `xml:"fixed,attr"`
			VideoEncoder   *VideoEncoder `xml:"VideoEncoderConfiguration"`
			Configurations struct {
				VideoEncoder *VideoEncoder `xml:"VideoEncoder"`
			}
		}
	}
	body := ""
	if m.namespace == Media2Namespace {
		body = `<t:Type>All</t:Type>`
	}
	if err := m.client.call(ctx, m.endpoint, m.namespace, "GetProfiles", body, &response); err != nil {
		return nil, err
	}
	out := make([]Profile, 0, len(response.Profiles))
	seen := make(map[string]bool)
	for _, p := range response.Profiles {
		if strings.TrimSpace(p.Token) == "" || len(p.Token) > 1024 || seen[p.Token] {
			return nil, ErrInvalidResponse
		}
		seen[p.Token] = true
		enc := p.VideoEncoder
		if m.namespace == Media2Namespace {
			enc = p.Configurations.VideoEncoder
		}
		out = append(out, Profile{Token: p.Token, Name: p.Name, Fixed: p.Fixed, VideoEncoder: enc})
	}
	return out, nil
}

// StreamURI holds a returned RTSP address and the Media1 lifetime metadata.
// It does not establish an RTSP session, inject credentials, resolve DNS, or
// trust the destination. The caller must independently approve the returned
// host and add RTSP credentials if requested by that trusted device.
type StreamURI struct {
	URL                                     *url.URL
	InvalidAfterConnect, InvalidAfterReboot *bool
	Timeout                                 string // XML Schema duration, e.g. PT0S; absent on Media2.
}

// StreamURI requests RTP/RTSP/TCP unicast streaming for the selected profile.
// This matches the optional rtsp.Reader's interleaved TCP transport.
func (m *MediaClient) StreamURI(ctx context.Context, profileToken string) (StreamURI, error) {
	if strings.TrimSpace(profileToken) == "" || len(profileToken) > 1024 {
		return StreamURI{}, errors.New("onvif: invalid profile token")
	}
	var response struct {
		URI      string `xml:"Uri"`
		MediaURI struct {
			URI                 string `xml:"Uri"`
			InvalidAfterConnect *bool
			InvalidAfterReboot  *bool
			Timeout             string
		} `xml:"MediaUri"`
	}
	body := `<t:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream><tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></t:StreamSetup><t:ProfileToken>` + escape(profileToken) + `</t:ProfileToken>`
	if m.namespace == Media2Namespace {
		body = `<t:Protocol>RTSP</t:Protocol><t:ProfileToken>` + escape(profileToken) + `</t:ProfileToken>`
	}
	if err := m.client.call(ctx, m.endpoint, m.namespace, "GetStreamUri", body, &response); err != nil {
		return StreamURI{}, err
	}
	raw := response.MediaURI.URI
	if m.namespace == Media2Namespace {
		raw = response.URI
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "rtsp" && u.Scheme != "rtsps") || u.Opaque != "" || u.Fragment != "" || u.User != nil || len(raw) > 4096 {
		return StreamURI{}, ErrInvalidResponse
	}
	return StreamURI{URL: u, InvalidAfterConnect: response.MediaURI.InvalidAfterConnect, InvalidAfterReboot: response.MediaURI.InvalidAfterReboot, Timeout: response.MediaURI.Timeout}, nil
}

// DeviceInformation is read-only identity metadata from a caller-selected
// camera. SerialNumber and HardwareID may be private; the SDK does not log
// or persist these values.
type DeviceInformation struct {
	Manufacturer    string
	Model           string
	FirmwareVersion string
	SerialNumber    string
	HardwareID      string `xml:"HardwareId"`
}

// DeviceInformation reads the selected device's manufacturer/model/firmware
// identifiers without changing its configuration.
func (c *Client) DeviceInformation(ctx context.Context) (DeviceInformation, error) {
	var d DeviceInformation
	if err := c.call(ctx, c.device, DeviceNamespace, "GetDeviceInformation", "", &d); err != nil {
		return DeviceInformation{}, err
	}
	return d, nil
}
