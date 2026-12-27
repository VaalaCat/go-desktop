package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	rdpclient "github.com/VaalaCat/go-desktop/protocol/rdp/client"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"github.com/VaalaCat/go-desktop/transport/websocket"
	ws "github.com/coder/websocket"
)

// The child invokes the actual command entrypoint (including exit codes,
// argument parsing, diagnostics and OS streams), without the expense of
// compiling another binary during every test.
func TestCLIProcess(t *testing.T) {
	if os.Getenv("GO_DESKTOP_TEST_ENTRYPOINT") != "1" {
		return
	}
	for i, a := range os.Args {
		if a == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}
	os.Exit(2)
}

func entrypoint(ctx context.Context, extraEnv map[string]string, args ...string) *exec.Cmd {
	argv := append([]string{"-test.run=^TestCLIProcess$", "--"}, args...)
	binary := os.Getenv("GO_DESKTOP_TEST_BINARY")
	if binary == "" {
		binary = os.Args[0]
	} else {
		argv = args
	}
	cmd := exec.CommandContext(ctx, binary, argv...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GO_DESKTOP_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GO_DESKTOP_TEST_ENTRYPOINT=1")
	for name, value := range extraEnv {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

func TestCLIConfigEntrypoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	const selected = "CLIpass!"
	server := entrypoint(ctx, nil, "serve", "--synthetic", "--protocol", "rfb", "--vnc-listen", "127.0.0.1:0", "--http=", "--password", selected, "--width", "64", "--height", "48")
	logs, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Process.Kill(); _ = server.Wait() }()
	scanner := bufio.NewScanner(logs)
	var addr string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, selected) {
			t.Fatal("secret in server logs")
		}
		if after, found := strings.CutPrefix(line, "VNC listening: vnc://"); found {
			addr, _, _ = strings.Cut(after, " ")
			break
		}
	}
	if addr == "" {
		t.Fatal("server did not announce listener", scanner.Err())
	}
	out := filepath.Join(dir, "frame.png")
	clientCfg := filepath.Join(dir, "client.json")
	if err = os.WriteFile(clientCfg, []byte(`{"protocol":"vnc","addr":"`+addr+`","password":"wrong123"}`), 0600); err != nil {
		t.Fatal(err)
	}
	common := []string{"capture", "--config", clientCfg, "--out", out}
	good := entrypoint(ctx, map[string]string{"GO_DESKTOP_PASSWORD": selected}, common...)
	if _, err = good.CombinedOutput(); err != nil {
		t.Fatal("credential from environment rejected", err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.DecodeConfig(f)
	f.Close()
	if err != nil || img.Width != 64 || img.Height != 48 {
		t.Fatal("wrong frame size", img, err)
	}
	for _, tc := range []struct {
		args []string
		env  map[string]string
	}{
		{common, nil},
		{append(append([]string{}, common...), "--password", "filePass"), map[string]string{"GO_DESKTOP_PASSWORD": selected}},
		{[]string{"serve", "--password=" + selected + "too-long"}, nil},
		{[]string{"serve", "--fps=" + selected}, nil},
	} {
		output, e := entrypoint(ctx, tc.env, tc.args...).CombinedOutput()
		if e == nil {
			t.Fatal("invalid command accepted")
		}
		for _, s := range []string{selected, "filePass", "wrong123", "envPass!"} {
			if bytes.Contains(output, []byte(s)) {
				t.Fatal("secret in failure logs")
			}
		}
	}
}

func TestServeSharedDesktop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := entrypoint(ctx, nil, "serve", "--synthetic")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	addresses := make(map[string]string)
	var pin, lanHost string
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		t.Log(line)
		for _, scheme := range []string{"http", "vnc", "rdp"} {
			if _, raw, ok := strings.Cut(line, " listening: "+scheme+"://"); ok {
				addr, hint, _ := strings.Cut(raw, " ")
				if !strings.HasPrefix(addr, "0.0.0.0:") {
					t.Fatalf("expected IPv4 wildcard bind, got %s", line)
				}
				addresses[scheme] = strings.Replace(addr, "0.0.0.0", "127.0.0.1", 1)
				if scheme == "http" {
					if url, ok := strings.CutPrefix(hint, "(LAN: http://"); ok {
						lanHost = strings.TrimSuffix(url, ")")
					}
				}
			}
		}
		if value, ok := strings.CutPrefix(line, "RDP certificate: SHA256:"); ok {
			pin = value
			break
		}
	}
	if len(addresses) != 3 || len(pin) != 64 {
		t.Fatalf("invalid startup: %v / %q", addresses, pin)
	}
	if lanHost != "" {
		addresses["http"] = lanHost
	}
	webURL := "http://" + addresses["http"]
	httpClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableCompression: true}}
	defer httpClient.CloseIdleConnections()
	readInfo := func() {
		t.Helper()
		res, err := httpClient.Get(webURL + "/api/info")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
			t.Fatal(res.Status, res.Header)
		}
		var info map[string]any
		if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
			t.Fatal(err)
		}
		_, vncPortText, _ := net.SplitHostPort(addresses["vnc"])
		_, rdpPortText, _ := net.SplitHostPort(addresses["rdp"])
		vncPort, _ := strconv.Atoi(vncPortText)
		rdpPort, _ := strconv.Atoi(rdpPortText)
		if len(info) != 12 || info["protocol"] != "native" || info["auth_path"] != "/api/auth" || info["session_path"] != "/session" || info["preview_path"] != "/session/preview" || info["mode"] != "synthetic" || info["ws_path"] != "/vnc" || info["vnc_port"] != float64(vncPort) || info["rdp_port"] != float64(rdpPort) ||
			info["rdp_username"] != "desktop" || info["rdp_fingerprint"] != "SHA256:"+pin || info["view_only"] != false || info["password_required"] != false {
			t.Fatalf("unexpected service info: %#v", info)
		}
	}
	readInfo()
	res, err := httpClient.Get(webURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Contains(bytes.ToLower(page), []byte("go-desktop")) {
		t.Fatalf("unable to read Web index: %v %v", res.Status, err)
	}
	if os.Getenv("GO_DESKTOP_TEST_BINARY") != "" {
		for _, tc := range []struct{ enc, want string }{{"gzip, deflate", "gzip"}, {"identity", ""}, {"gzip;q=0", ""}} {
			req, _ := http.NewRequestWithContext(ctx, "GET", webURL+"/go-desktop-browser.wasm", nil)
			req.Header.Set("Accept-Encoding", tc.enc)
			res, err := httpClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/wasm" || res.Header.Get("Content-Encoding") != tc.want || res.Header.Get("Vary") != "Accept-Encoding" {
				t.Fatalf("unexpected WASM response for %s: %s %v", tc.enc, res.Status, res.Header)
			}
			var wasm io.Reader = res.Body
			if tc.want == "gzip" {
				packed, err := gzip.NewReader(wasm)
				if err != nil {
					t.Fatal(err)
				}
				defer packed.Close()
				wasm = packed
			}
			var magic [8]byte
			if _, err := io.ReadFull(wasm, magic[:]); err != nil || string(magic[:]) != "\x00asm\x01\x00\x00\x00" {
				t.Fatalf("invalid WASM header: %x %v", magic, err)
			}
			if _, err := io.Copy(io.Discard, wasm); err != nil {
				t.Fatal(err)
			}
			t.Logf("WASM served for Accept-Encoding %q", tc.enc)
		}
	}

	// Connect Native Session with an optional preview lane and keep legacy endpoints open.
	const sid = "shared-desktop-test"
	wsURL := "ws://" + addresses["http"]
	previewDone := make(chan *ws.Conn, 1)
	go func() {
		conn, _, _ := ws.Dial(ctx, wsURL+"/session/preview?sid="+sid, nil)
		previewDone <- conn
	}()
	mainConn, err := websocket.Dial(ctx, wsURL+"/session?preview=1&sid="+sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	previewConn := <-previewDone
	if previewConn == nil {
		t.Fatal("preview WebSocket did not pair")
	}
	preview := testPreviewSocket{previewConn}
	native, err := session.ConnectLanes(ctx, session.Lanes{Control: mainConn, Preview: preview}, session.ClientConfig{
		TrustedStream: true, Requested: session.FeatureFrames | session.FeatureHybridVisual | session.FeatureVisualRaster | session.FeatureRetainedExact | session.FeatureOutputSize | session.FeatureInput | session.FeatureCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	if native.Features().Has(session.FeatureCursor) {
		_, err := native.Cursor(ctx)
		t.Fatalf("synthetic desktop advertised an independent cursor (cursor request: %v)", err)
	}
	if !native.Features().Has(session.FeaturePreviewLane | session.FeatureHybridVisual | session.FeatureOutputSize | session.FeatureInput) {
		t.Fatalf("missing Native features: %#x", native.Features())
	}
	readNative := func(size image.Point) session.VisualUpdate {
		t.Helper()
		for {
			u, err := native.NextVisual(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if u.Mode == session.VisualLossless && u.Size() == size {
				return u
			}
		}
	}
	firstNative := readNative(image.Pt(1280, 720))
	if err := native.SetOutputSize(ctx, 50, image.Point{}); err != nil {
		t.Fatal(err)
	}
	readNative(image.Pt(640, 360))
	preview.Close()
	if err := native.SetOutputSize(ctx, 100, image.Point{}); err != nil {
		t.Fatal(err)
	}
	readNative(image.Pt(1280, 720))
	t.Log("Native Session negotiated preview, resized its viewport, and survived preview disconnect")
	dialTCP := func(address string) net.Conn {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	vnc, err := rfb.Connect(ctx, dialTCP(addresses["vnc"]), rfb.ClientConfig{AllowNone: true})
	if err != nil {
		t.Fatal(err)
	}
	defer vnc.Close()
	webConn, err := websocket.Dial(ctx, "ws://"+addresses["http"]+"/vnc", nil)
	if err != nil {
		t.Fatal(err)
	}
	web, err := rfb.Connect(ctx, webConn, rfb.ClientConfig{AllowNone: true})
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	rdp, err := rdpclient.Connect(ctx, dialTCP(addresses["rdp"]), rdpclient.ClientConfig{CertificateFingerprint: pin, Username: "desktop", Width: 1280, Height: 720})
	if err != nil {
		t.Fatal(err)
	}
	defer rdp.Close()
	bounds := image.Rect(0, 0, 1280, 720)
	rdpFrame, err := rdp.ReadFrame(500 * time.Millisecond)
	for errors.Is(err, rdpclient.ErrNoUpdate) && ctx.Err() == nil {
		rdpFrame, err = rdp.ReadFrame(500 * time.Millisecond)
	}
	if err != nil || rdpFrame.Buffer == nil || rdpFrame.Buffer.Bounds() != bounds {
		t.Fatalf("RDP did not receive a 1280x720 frame: %v", err)
	}
	rfbFrame := func(peer *rfb.Client, point image.Point) []byte {
		t.Helper()
		if err := peer.Request(bounds, false); err != nil {
			t.Fatal(err)
		}
		u, err := peer.ReadUpdate()
		if err != nil || u.Buffer == nil || u.Buffer.Bounds() != bounds {
			t.Fatalf("VNC did not receive a 1280x720 frame: %v", err)
		}
		return bytes.Clone(u.Buffer.Row(point.Y, point.X, 1))
	}
	strokePixel := image.Pt(280, 200)
	baseline := rfbFrame(vnc, strokePixel)
	if !bytes.Equal(firstNative.Frame.Buffer.Row(strokePixel.Y, strokePixel.X, 1), baseline) || !bytes.Equal(rfbFrame(web, strokePixel), baseline) || !bytes.Equal(rdpFrame.Buffer.Row(strokePixel.Y, strokePixel.X, 1), baseline) {
		t.Fatal("initial canvas differs between protocols")
	}
	for _, p := range []desktop.Event{{Kind: desktop.Pointer, Position: image.Pt(200, 200), Buttons: 1}, {Kind: desktop.Pointer, Position: image.Pt(360, 200), Buttons: 1}, {Kind: desktop.Pointer, Position: image.Pt(360, 200)}} {
		if err := native.Input(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	for {
		rdpFrame, err = rdp.ReadFrame(500 * time.Millisecond)
		if err != nil && !errors.Is(err, rdpclient.ErrNoUpdate) {
			t.Fatal(err)
		}
		if err == nil && !bytes.Equal(rdpFrame.Buffer.Row(strokePixel.Y, strokePixel.X, 1), baseline) {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("Native Session stroke did not appear over RDP")
		}
	}
	stroke := bytes.Clone(rdpFrame.Buffer.Row(strokePixel.Y, strokePixel.X, 1))
	for _, peer := range []*rfb.Client{vnc, web} {
		if got := rfbFrame(peer, strokePixel); !bytes.Equal(got, stroke) {
			t.Fatalf("RFB did not see the Native Session stroke: got %v, want %v", got, stroke)
		}
	}
	t.Log("Native Session input reached TCP VNC, the RFB WebSocket and TCP RDP")
	if err := rdp.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	for _, peer := range []*rfb.Client{vnc, web} {
		if got := rfbFrame(peer, strokePixel); !bytes.Equal(got, stroke) {
			t.Fatalf("RDP disconnect changed the shared framebuffer: %v", got)
		}
	}
	readInfo()
	t.Log("VNC, WebSocket and HTTP remained available after RDP disconnected")
}

// testPreviewSocket preserves WebSocket message boundaries for the Go Session client.
type testPreviewSocket struct{ *ws.Conn }

func (p testPreviewSocket) MaxDatagramSize() int           { return 256 << 10 }
func (p testPreviewSocket) WaitSend(context.Context) error { return io.ErrClosedPipe }
func (p testPreviewSocket) TrySend([]byte) bool            { return false }
func (p testPreviewSocket) Receive(ctx context.Context) ([]byte, error) {
	_, b, err := p.Read(ctx)
	return b, err
}
func (p testPreviewSocket) Close() error { return p.CloseNow() }
