package rtsp

import (
	"bytes"
	"context"
	"fmt"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/VaalaCat/go-desktop/media/mpegts"
	"github.com/VaalaCat/go-desktop/protocol/onvif"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	h264 "github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type handler struct{ stream *gortsplib.ServerStream }

func (h *handler) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}
func (h *handler) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}
func (h *handler) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

type fragmented struct{ net.Conn }

func (c fragmented) Read(b []byte) (int, error) { return c.Conn.Read(b[:min(47, len(b))]) }
func (c fragmented) Write(b []byte) (int, error) {
	n := 0
	for n < len(b) {
		k, e := c.Conn.Write(b[n:min(n+31, len(b))])
		n += k
		if e != nil {
			return n, e
		}
	}
	return n, nil
}
func fixture(t *testing.T) [][][]byte {
	t.Helper()
	p, e := os.ReadFile("testdata/synthetic-2frames.h264")
	if e != nil {
		t.Fatal(e)
	}
	var nalus h264.AnnexB
	if e = nalus.Unmarshal(p); e != nil {
		t.Fatal(e)
	}
	var frames [][][]byte
	for _, n := range nalus {
		if n[0]&31 == 9 || len(frames) == 0 {
			frames = append(frames, nil)
		}
		frames[len(frames)-1] = append(frames[len(frames)-1], n)
	}
	if len(frames) != 2 {
		t.Fatal("expected two access units", len(frames))
	}
	return frames
}
func TestRTSPIngestAndRecord(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	frames := fixture(t)
	f := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
	for _, n := range frames[0] {
		switch n[0] & 31 {
		case 7:
			f.SPS = n
		case 8:
			f.PPS = n
		}
	}
	m := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f}}
	desc := &description.Session{Medias: []*description.Media{m}}
	h := &handler{}
	var address string
	s := &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: h, Listen: func(n, a string) (net.Listener, error) {
		l, e := net.Listen(n, a)
		if e == nil {
			address = l.Addr().String()
		}
		return l, e
	}}
	if e := s.Start(); e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	h.stream = &gortsplib.ServerStream{Server: s, Desc: desc}
	if e := h.stream.Initialize(); e != nil {
		t.Fatal(e)
	}
	defer h.stream.Close()
	var dials atomic.Int32
	streamURI := resolveONVIFFixture(t, ctx, "rtsp://"+address+"/fixture")
	r, e := Open(ctx, streamURI, Options{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		c, e := (&net.Dialer{}).DialContext(ctx, network, address)
		if e != nil {
			return nil, e
		}
		return fragmented{c}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer r.Close()
	enc := &rtph264.Encoder{PayloadType: 96, PacketizationMode: 1, PayloadMaxSize: 200}
	if e = enc.Init(); e != nil {
		t.Fatal(e)
	}
	var output bytes.Buffer
	rec, e := mpegts.NewRecorder(&output)
	if e != nil {
		t.Fatal(e)
	}
	var first int64
	count := 0
	for i, au := range frames {
		packets, e := enc.Encode(au)
		if e != nil {
			t.Fatal(e)
		}
		count += len(packets)
		for _, p := range packets {
			p.Timestamp = uint32(i*3000 + 100000)
			if e = h.stream.WritePacketRTP(m, p); e != nil {
				t.Fatal(e)
			}
		}
		sample, e := r.Next(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if sample.Codec != media.H264 || sample.TimeScale != 90000 || sample.Keyframe != (i == 0) || sample.Discontinuity != (i == 0) {
			t.Fatalf("unexpected metadata %+v", sample)
		}
		if i == 0 {
			first = sample.PTS
		} else if sample.PTS-first != 3000 {
			t.Fatalf("wrong timestamp delta %d", sample.PTS-first)
		}
		var actual h264.AnnexB
		if e = actual.Unmarshal(sample.Data); e != nil {
			t.Fatal(e)
		}
		for _, n := range au {
			kind := n[0] & 31
			if kind != 1 && kind != 5 {
				continue
			}
			found := false
			for _, got := range actual {
				if bytes.Equal(n, got) {
					found = true
				}
			}
			if !found {
				t.Fatal("video NALU lost")
			}
		}
		if e = rec.WriteSample(ctx, sample); e != nil {
			t.Fatal(e)
		}
		t.Logf("frame %d RTSP packetized=%d PTS=%d AnnexB=%d bytes IDR=%v", i+1, len(packets), sample.PTS, len(sample.Data), sample.Keyframe)
	}
	if e = rec.Close(); e != nil {
		t.Fatal(e)
	}
	if dials.Load() != 1 || count < 4 || output.Len() < 188 || output.Len()%188 != 0 || output.Bytes()[0] != 0x47 {
		t.Fatal("not genuine MPEG-TS", dials.Load(), count, output.Len())
	}
	t.Logf("PASS RTSP DESCRIBE/SETUP/PLAY over caller-owned fragmented transport, %d RTP packets, %d-byte MPEG-TS recording", count, output.Len())
	if name := os.Getenv("GO_DESKTOP_RTSP_RECORDING"); name != "" {
		if e = os.WriteFile(name, output.Bytes(), 0600); e != nil {
			t.Fatal(e)
		}
	}
	if name := os.Getenv("GO_DESKTOP_RTSP_SCREENSHOT"); name != "" {
		cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-threads", "1", "-f", "mpegts", "-i", "pipe:0", "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "bgra", "-threads", "1", "pipe:1")
		cmd.Stdin = bytes.NewReader(output.Bytes())
		raw, e := cmd.Output()
		if e != nil {
			t.Fatal(e)
		}
		const n = 320 * 180 * 4
		if len(raw) != 2*n {
			t.Fatal("expected two independently decoded frames", len(raw))
		}
		last := raw[n:]
		im := image.NewNRGBA(image.Rect(0, 0, 320, 180))
		for i := 0; i < len(last); i += 4 {
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = last[i+2], last[i+1], last[i], 255
		}
		p := im.NRGBAAt(60, 60)
		if p.G < 100 || p.G > 122 || p.R > 28 {
			t.Fatal("wrong decoded changed panel", p)
		}
		f, e := os.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if e = png.Encode(f, im); e != nil {
			t.Fatal(e)
		}
		f.Close()
		t.Log("independent FFmpeg fixture decoded both recorded MPEG-TS frames")
	}
}

// resolveONVIFFixture exercises the device-to-RTSP handoff through the public
// ONVIF API against a local SOAP fixture, then supplies the advertised URI
// to the independently running actual RTSP/TCP fixture above.
func resolveONVIFFixture(t *testing.T, ctx context.Context, stream string) string {
	t.Helper()
	listener := httptest.NewUnstartedServer(nil)
	endpoint := "http://" + listener.Listener.Addr().String()
	listener.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		var ns, op, body string
		switch {
		case strings.Contains(string(b), "<t:GetServices>"):
			ns = onvif.DeviceNamespace
			op = "GetServices"
			body = "<t:Service><t:Namespace>" + onvif.MediaNamespace + "</t:Namespace><t:XAddr>" + endpoint + "/media</t:XAddr></t:Service>"
		case strings.Contains(string(b), "<t:GetProfiles>"):
			ns = onvif.MediaNamespace
			op = "GetProfiles"
			body = "<t:Profiles token=\"fixture\"><t:Name>Fixture</t:Name><t:VideoEncoderConfiguration><t:Encoding>H264</t:Encoding></t:VideoEncoderConfiguration></t:Profiles>"
		case strings.Contains(string(b), "<t:GetStreamUri>"):
			ns = onvif.MediaNamespace
			op = "GetStreamUri"
			body = "<t:MediaUri><t:Uri>" + stream + "</t:Uri></t:MediaUri>"
		default:
			t.Error("unsupported SOAP operation")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/soap+xml")
		fmt.Fprintf(w, "<s:Envelope xmlns:s=\"http://www.w3.org/2003/05/soap-envelope\" xmlns:t=\"%s\"><s:Body><t:%sResponse>%s</t:%sResponse></s:Body></s:Envelope>", ns, op, body, op)
	})
	listener.Start()
	defer listener.Close()
	c, err := onvif.New(onvif.Config{Endpoint: endpoint + "/device"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	services, err := c.Services(ctx)
	if err != nil || len(services) != 1 {
		t.Fatalf("ONVIF services: %v %v", services, err)
	}
	m, err := c.Media(services[0])
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := m.Profiles(ctx)
	if err != nil || len(profiles) != 1 {
		t.Fatalf("ONVIF profiles: %v %v", profiles, err)
	}
	uri, err := m.StreamURI(ctx, profiles[0].Token)
	if err != nil {
		t.Fatal(err)
	}
	return uri.URL.String()
}
