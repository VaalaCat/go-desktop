package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"math"
	"net"
	"os"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	"github.com/VaalaCat/go-desktop/media"
	"github.com/VaalaCat/go-desktop/protocol/session"
)

const defaultVideoCodecs = "h264,h265,av1"

func multiMode(mode string) bool {
	return mode == "multi" || mode == "native-multi" || mode == "multi-adaptive" || mode == "native-multi-adaptive"
}
func parseVideoCodecs(list string) ([]media.Codec, error) {
	if strings.TrimSpace(list) == "" {
		list = defaultVideoCodecs
	}
	seen := map[media.Codec]bool{}
	var out []media.Codec
	for _, item := range strings.Split(list, ",") {
		c := media.Codec(strings.TrimSpace(strings.ToLower(item)))
		switch c {
		case media.H264, media.H265, media.AV1, media.VP8, media.VP9:
		default:
			return nil, fmt.Errorf("unknown Session video codec %q (use h264,h265,av1,vp8,vp9)", item)
		}
		if seen[c] {
			return nil, fmt.Errorf("duplicate Session video codec %q", c)
		}
		seen[c] = true
		out = append(out, c)
	}
	return out, nil
}
func validateVideoFlags(proto, mode, list, node string) error {
	if mode == "auto" && proto != "session" {
		return fmt.Errorf("auto video requires native-stdio -protocol session")
	}
	if multiMode(mode) && proto != "session" {
		return fmt.Errorf("multi-codec video is a Session feature; RFB remains H264")
	}
	if mode != "auto" && !multiMode(mode) && (list != "" || node != "") {
		return fmt.Errorf("-codecs and -video-render-node require Session -video auto, multi, native-multi, multi-adaptive or native-multi-adaptive")
	}
	_, err := parseVideoCodecs(list)
	return err
}
func probeVideo(ctx context.Context, f VideoFactories, node string) (video.Provider, []video.Capability, error) {
	if f.Provider == nil {
		return nil, nil, fmt.Errorf("multi-codec video requires optional hardware-enabled go-desktop binary")
	}
	p := f.Provider(node)
	if p == nil {
		return nil, nil, video.ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	caps, err := p.Probe(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("video provider probe: %w", err)
	}
	if caps == nil {
		caps = []video.Capability{}
	}
	return p, caps, nil
}
func supportsVideo(caps []video.Capability, codec media.Codec, native, encode bool) bool {
	for _, c := range caps {
		if c.Codec != codec || !c.Hardware || !native && c.NativeOnly {
			continue
		}
		if native && encode && c.Encode && c.NativeEncode || native && !encode && c.Decode && c.NativeDecode || !native && encode && c.Encode || !native && !encode && c.Decode {
			return true
		}
	}
	return false
}
func selectVideo(ctx context.Context, f VideoFactories, logger *log.Logger, list, node string, native, encode bool) (video.Provider, []media.Codec, error) {
	requested, err := parseVideoCodecs(list)
	if err != nil {
		return nil, nil, err
	}
	p, caps, err := probeVideo(ctx, f, node)
	if err != nil {
		return nil, nil, err
	}
	chosen := make([]media.Codec, 0, len(requested))
	for _, c := range requested {
		if supportsVideo(caps, c, native, encode) {
			chosen = append(chosen, c)
		} else {
			logger.Printf("requested video codec %s unavailable (native=%t encode=%t); not advertised", c, native, encode)
		}
	}
	if len(chosen) == 0 {
		return nil, nil, fmt.Errorf("no requested hardware codec available (native=%t encode=%t): %w", native, encode, video.ErrUnsupported)
	}
	logger.Printf("Session hardware codec offer: %v (native=%t encode=%t)", chosen, native, encode)
	return p, chosen, nil
}
func configureMultiServer(ctx context.Context, c *session.ServerConfig, f VideoFactories, logger *log.Logger, mode, list, node string, fps float64, bitrate int) error {
	if math.IsNaN(fps) || math.IsInf(fps, 0) || fps < 1 || fps > 120 || bitrate < 1000 || bitrate > 100_000_000 {
		return fmt.Errorf("invalid multi-codec video fps/bitrate")
	}
	native := mode == "native-multi" || mode == "native-multi-adaptive"
	p, codecs, err := selectVideo(ctx, f, logger, list, node, native, true)
	if err != nil {
		return err
	}
	c.VideoProvider, c.VideoCodecs, c.VideoNative = p, codecs, native
	c.VideoFPS, c.VideoBitrate = fps, bitrate
	c.NativeVideoOnly = mode == "multi" || mode == "native-multi"
	if !c.NativeVideoOnly {
		c.Hybrid = &session.AdaptiveVideoPolicy{Region: &session.RegionVideoPolicy{}}
		c.Pacing = &session.PacingPolicy{}
	}
	return nil
}
func (c *command) videoCapabilities(ctx context.Context, args []string) error {
	fs := c.flags("video-capabilities")
	node := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	if err := cliconfig.Parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected video-capabilities arguments")
	}
	_, caps, err := probeVideo(ctx, c.video, *node)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(caps)
}

type nativeDecodeReport struct {
	Result        string
	Codec         media.Codec
	Width, Height int
	Sequence      uint64
	PTS           int64
	TimeScale     uint32
	Kind          frame.SurfaceKind
	Format        frame.SurfaceFormat
}

func saveNativeDecode(p *video.Picture, packet session.VideoPacket, out string) error {
	if p == nil || p.Surface == nil || p.Buffer != nil {
		return fmt.Errorf("native decode did not produce a native-only picture")
	}
	desc, err := p.Surface.Desc()
	if err != nil {
		return err
	}
	if desc.Size != packet.Size {
		return fmt.Errorf("native video wrong dimensions")
	}
	// Only descriptor information. Never map a native picture just to
	// provide a PNG, nor serialize process-local texture handles.
	report := nativeDecodeReport{Result: "native picture decoded (no CPU pixels requested)", Codec: packet.Codec, Width: desc.Size.X, Height: desc.Size.Y, Sequence: packet.Sequence, PTS: p.PTS, TimeScale: p.TimeScale, Kind: desc.Kind, Format: desc.Format}
	file, err := os.Create(out)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	return errors.Join(enc.Encode(report), file.Close())
}
func (c *command) captureMulti(ctx context.Context, conn io.ReadWriteCloser, out, mode, list, node string) error {
	if mode == "native-multi-adaptive" {
		conn.Close()
		return fmt.Errorf("native-multi-adaptive is a server mode; capture with -video multi-adaptive for CPU composition")
	}
	native := mode == "native-multi"
	if native && !strings.HasSuffix(strings.ToLower(out), ".json") {
		conn.Close()
		return fmt.Errorf("native-multi decoding yields a GPU lease, not a PNG; set -out report.json for native-only metadata")
	}
	provider, codecs, err := selectVideo(ctx, c.video, c.log, list, node, native, false)
	if err != nil {
		conn.Close()
		return err
	}
	requested := session.FeatureNativeVideo
	if mode == "multi-adaptive" {
		requested = session.FeatureHybridVisual | session.FeatureFrames | session.FeatureRegionVisual
	}
	peer, err := session.Connect(ctx, conn, session.ClientConfig{TrustedStream: true, Requested: requested, VideoCodecs: codecs})
	if err != nil {
		return err
	}
	defer peer.Close()
	if peer.VideoCodec() == "" && mode != "multi-adaptive" {
		return fmt.Errorf("peer negotiated no Session video codec")
	}
	dec := session.CodecDecoder{Provider: provider, Native: native}
	defer dec.Close()
	var packet session.VideoPacket
	var visual session.VisualUpdate
	if mode == "multi-adaptive" {
		visual, err = peer.NextVisual(ctx)
		if err != nil {
			return err
		}
		if visual.Mode == session.VisualLossless {
			return saveFrame(visual.Frame.Buffer, out)
		}
		packet = visual.Video
	} else {
		packet, err = peer.NextVideo(ctx)
		if err != nil {
			return err
		}
	}
	allowed := false
	for _, offered := range codecs {
		if packet.Codec == offered {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("peer sent unoffered video codec %s", packet.Codec)
	}
	picture, err := dec.Decode(ctx, packet)
	if err != nil {
		return err
	}
	defer picture.Close()
	if native {
		return saveNativeDecode(picture, packet, out)
	}
	if picture == nil || picture.Buffer == nil || picture.Surface != nil || picture.Buffer.Bounds().Size() != packet.Size {
		return fmt.Errorf("Session multi-codec CPU decoder wrong representation or dimensions")
	}
	if visual.Mode == session.VisualRegion {
		b := visual.Frame.Buffer.Clone()
		for y := 0; y < visual.Region.Dy(); y++ {
			copy(b.Row(visual.Region.Min.Y+y, visual.Region.Min.X, visual.Region.Dx()), picture.Buffer.Row(y, 0, picture.Buffer.Width))
		}
		return saveFrame(b, out)
	}
	c.log.Printf("captured Session %s %dx%d seq=%d", peer.VideoCodec(), packet.Size.X, packet.Size.Y, packet.Sequence)
	return saveFrame(picture.Buffer, out)
}

type codecDiagnostic struct {
	Codec                   media.Codec
	Result                  string
	Error                   string `json:",omitempty"`
	Frames                  int
	Bytes                   int
	ExpectedRGB, DecodedRGB [3]byte
}
type multiReport struct {
	Result       string
	Capabilities []video.Capability
	Codecs       []codecDiagnostic
	NativeResult string
	NativeCodecs []nativeCodecDiagnostic
}

// videoCheck is a local diagnostic of the real Session SDK and optional
// hardware provider. No capture permission, system input or listener.
func (c *command) videoCheck(ctx context.Context, args []string) error {
	fs := c.flags("video-check")
	list := fs.String("codecs", "", "ordered codecs to check (default "+defaultVideoCodecs+")")
	node := fs.String("video-render-node", "", "explicit Linux hardware codec render node")
	if err := cliconfig.Parse(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected video-check arguments")
	}
	requested, err := parseVideoCodecs(*list)
	if err != nil {
		return err
	}
	provider, caps, err := probeVideo(ctx, c.video, *node)
	if err != nil {
		return err
	}
	r := multiReport{Result: "unavailable", Capabilities: caps}
	var fail error
	passed := 0
	for _, codec := range requested {
		d := codecDiagnostic{Codec: codec, Result: "unavailable"}
		if supportsVideo(caps, codec, false, true) && supportsVideo(caps, codec, false, false) {
			call, cancel := context.WithTimeout(ctx, 20*time.Second)
			e := checkSyntheticCodec(call, provider, codec, &d)
			cancel()
			if e != nil {
				d.Result = "FAIL"
				d.Error = e.Error()
				fail = errors.Join(fail, fmt.Errorf("%s: %w", codec, e))
			} else {
				d.Result = "PASS"
				passed++
			}
		} else {
			d.Error = "hardware CPU encode and decode both required; not attempted"
		}
		r.Codecs = append(r.Codecs, d)
	}
	if fail != nil {
		r.Result = "FAIL"
	} else if passed > 0 {
		r.Result = "PASS supported hardware codec Session round trips"
	}
	r.NativeResult = "unavailable"
	var nativeFail error
	nativePassed := 0
	for _, codec := range requested {
		call, cancel := context.WithTimeout(ctx, 20*time.Second)
		d, e := nativeCheck(call, provider, caps, codec)
		cancel()
		r.NativeCodecs = append(r.NativeCodecs, d)
		if e != nil {
			nativeFail = errors.Join(nativeFail, fmt.Errorf("%s native: %w", codec, e))
		} else if d.Result == "PASS" {
			nativePassed++
		}
	}
	if nativeFail != nil {
		r.NativeResult = "FAIL"
	} else if nativePassed > 0 {
		r.NativeResult = "PASS supported hardware native codec paths"
	}
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	if err = enc.Encode(r); err != nil {
		return err
	}
	if fail != nil || nativeFail != nil {
		return errors.Join(fail, nativeFail)
	}
	if passed == 0 && nativePassed == 0 {
		return fmt.Errorf("no requested codec passed a hardware CPU roundtrip or native codec check: %w", video.ErrUnsupported)
	}
	return nil
}

func checkSyntheticCodec(parent context.Context, provider video.Provider, codec media.Codec, r *codecDiagnostic) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	size := image.Pt(320, 192)
	pattern := func(rgb [3]byte) *frame.Buffer {
		b, _ := frame.New(size.X, size.Y, 0)
		for y := 0; y < size.Y; y++ {
			for x := 0; x < size.X; x++ {
				c := [3]byte{22, 40, 66}
				if x >= 40 && x < 280 && y >= 32 && y < 160 {
					c = rgb
				}
				i := y*b.Stride + x*4
				b.Pix[i], b.Pix[i+1], b.Pix[i+2], b.Pix[i+3] = c[2], c[1], c[0], 255
			}
		}
		return b
	}
	colors := [][3]byte{{32, 92, 155}, {178, 58, 36}}
	source, err := memory.New(pattern(colors[0]))
	if err != nil {
		return err
	}
	defer source.Close()
	a, b := net.Pipe()
	done := make(chan error, 1)
	s := session.NewServer(source, session.ServerConfig{TrustedStream: true, NativeVideoOnly: true, VideoProvider: provider, VideoCodecs: []media.Codec{codec}, VideoFPS: 30, VideoBitrate: 2_000_000})
	go func() { done <- s.ServeConn(ctx, a) }()
	defer func() {
		cancel()
		a.Close()
		b.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}()
	c, err := session.Connect(ctx, b, session.ClientConfig{TrustedStream: true, Requested: session.FeatureNativeVideo, VideoCodecs: []media.Codec{codec}})
	if err != nil {
		return err
	}
	defer c.Close()
	if c.VideoCodec() != codec {
		return fmt.Errorf("unexpected negotiated codec %s", c.VideoCodec())
	}
	d := session.CodecDecoder{Provider: provider}
	defer d.Close()
	var last uint64
	for i, want := range colors {
		if i > 0 {
			if err = source.Publish(pattern(want)); err != nil {
				return err
			}
		}
		pkt, err := c.NextVideo(ctx)
		if err != nil {
			select {
			case serverErr := <-done:
				return fmt.Errorf("Session frame %d server output: %w", i+1, errors.Join(err, serverErr))
			default:
				return fmt.Errorf("Session frame %d packet receive: %w", i+1, err)
			}
		}
		if pkt.Codec != codec || pkt.Size != size || pkt.Sequence <= last || !pkt.Keyframe && i == 0 {
			return fmt.Errorf("unexpected Session video packet codec=%s size=%v seq=%d key=%t", pkt.Codec, pkt.Size, pkt.Sequence, pkt.Keyframe)
		}
		pic, err := d.Decode(ctx, pkt)
		if err != nil {
			return fmt.Errorf("Session frame %d decode: %w", i+1, err)
		}
		if pic == nil || pic.Buffer == nil || pic.Surface != nil || pic.Buffer.Bounds().Size() != size {
			if pic != nil {
				pic.Close()
			}
			return fmt.Errorf("invalid CPU picture")
		}
		v := pic.Buffer.Row(size.Y/2, size.X/2, 1)
		got := [3]byte{v[2], v[1], v[0]}
		pic.Close()
		r.ExpectedRGB, r.DecodedRGB = want, got
		r.Bytes += len(pkt.Payload())
		r.Frames++
		for k := range got {
			diff := int(got[k]) - int(want[k])
			if diff < -18 || diff > 18 {
				return fmt.Errorf("synthetic color mismatch: got %v want %v", got, want)
			}
		}
		last = pkt.Sequence
	}
	return nil
}
