package cli

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	godesktop "github.com/VaalaCat/go-desktop"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/codec/video/hwcodec"
	"github.com/VaalaCat/go-desktop/protocol/session"
	ws "github.com/coder/websocket"
)

const previewPacketLimit = 8 << 10

type webDesktop struct {
	desktop           *godesktop.Session
	auth              *webAuth
	config            session.ServerConfig
	mu                sync.Mutex
	previewLanes      map[previewKey]*previewWebSocketLane
	previewRegistered chan struct{}
}

type previewKey struct{ sid, token string }

// serveSession 为每个主通道分配视口，登记可选预览通道并运行桌面会话。
func (d *webDesktop) serveSession(w http.ResponseWriter, r *http.Request) {
	// 1. 在升级前验证访问令牌和预览配对参数。
	token, ok := d.auth.authenticate(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	lanes := session.Lanes{}
	if r.URL.Query().Get("preview") == "1" {
		key := previewKey{sid: r.URL.Query().Get("sid"), token: token}
		if !validPreviewSID(key.sid) {
			http.Error(w, "Preview requires a valid sid", http.StatusBadRequest)
			return
		}
		lane := &previewWebSocketLane{ready: make(chan struct{}), done: make(chan struct{}), outgoing: make(chan []byte, 1), incoming: make(chan []byte, 1), space: make(chan struct{}, 1)}
		d.mu.Lock()
		if d.previewLanes[key] != nil {
			d.mu.Unlock()
			http.Error(w, "Preview sid is already in use", http.StatusConflict)
			return
		}
		d.previewLanes[key] = lane
		close(d.previewRegistered)
		d.previewRegistered = make(chan struct{})
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			delete(d.previewLanes, key)
			d.mu.Unlock()
			lane.Close()
		}()
		lanes.Preview = lane
	}

	// 2. 拿到新视口后升级，主通道不等待预览握手。
	view, err := d.desktop.AttachScaledViewport(d.config.AllowInput)
	if err != nil {
		http.Error(w, "Desktop unavailable", http.StatusServiceUnavailable)
		return
	}
	defer view.Close()
	conn, err := ws.Accept(w, r, nil)
	if err != nil {
		return
	}
	lanes.Control = ws.NetConn(ctx, conn, ws.MessageBinary)
	_ = session.NewServer(view, d.config).ServeLanes(ctx, lanes)
}

// servePreview 在短时间内查找同一个授权连接的预览通道，并绑定 WebSocket。
func (d *webDesktop) servePreview(w http.ResponseWriter, r *http.Request) {
	// 1. 验证身份和配对参数，等待主通道登记。
	token, ok := d.auth.authenticate(r)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	key := previewKey{sid: r.URL.Query().Get("sid"), token: token}
	if !validPreviewSID(key.sid) {
		http.Error(w, "Preview requires a valid sid", http.StatusBadRequest)
		return
	}
	wait, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var lane *previewWebSocketLane
	for lane == nil {
		d.mu.Lock()
		lane = d.previewLanes[key]
		registered := d.previewRegistered
		d.mu.Unlock()
		if lane != nil {
			break
		}
		select {
		case <-registered:
		case <-wait.Done():
			http.Error(w, "Preview session not found", http.StatusNotFound)
			return
		}
	}
	if !lane.attached.CompareAndSwap(false, true) {
		http.Error(w, "Preview already connected", http.StatusConflict)
		return
	}

	// 2. 预览断开只关闭自己的通道。
	conn, err := ws.Accept(w, r, nil)
	if err != nil {
		lane.attached.Store(false)
		return
	}
	defer lane.Close()
	lane.serve(r.Context(), conn)
}

func validPreviewSID(s string) bool { return len(s) > 0 && len(s) <= 128 }

type previewWebSocketLane struct {
	attached           atomic.Bool
	ready, done, space chan struct{}
	closeOnce          sync.Once
	outgoing, incoming chan []byte
}

func (l *previewWebSocketLane) MaxDatagramSize() int {
	select {
	case <-l.done:
		return 0
	default:
	}
	select {
	case <-l.ready:
		return previewPacketLimit
	default:
		return 0
	}
}

func (l *previewWebSocketLane) WaitSend(ctx context.Context) error {
	select {
	case <-l.done:
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	case <-l.ready:
	}
	for len(l.outgoing) == cap(l.outgoing) {
		select {
		case <-l.done:
			return io.EOF
		case <-ctx.Done():
			return ctx.Err()
		case <-l.space:
		}
	}
	select {
	case <-l.done:
		return io.EOF
	default:
		return ctx.Err()
	}
}

func (l *previewWebSocketLane) TrySend(packet []byte) bool {
	if limit := l.MaxDatagramSize(); len(packet) > limit || limit == 0 || len(l.outgoing) == cap(l.outgoing) {
		return false
	}
	select {
	case l.outgoing <- append([]byte(nil), packet...):
		return true
	default:
		return false
	}
}

func (l *previewWebSocketLane) Receive(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.done:
		return nil, io.EOF
	case packet := <-l.incoming:
		return packet, nil
	}
}

func (l *previewWebSocketLane) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

// serve 将 WebSocket 消息接入预览通道的两个有界队列。
func (l *previewWebSocketLane) serve(parent context.Context, conn *ws.Conn) {
	// 1. 初始化读写，并让任一端退出时关闭预览连接。
	ctx, cancel := context.WithCancel(parent)
	conn.SetReadLimit(previewPacketLimit)
	writerDone := make(chan struct{})
	defer func() { cancel(); conn.CloseNow(); <-writerDone }()
	go func() {
		defer close(writerDone)
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-l.done:
				return
			case packet := <-l.outgoing:
				select {
				case l.space <- struct{}{}:
				default:
				}
				writeCtx, stop := context.WithTimeout(ctx, 2*time.Second)
				err := conn.Write(writeCtx, ws.MessageBinary, packet)
				stop()
				if err != nil {
					return
				}
			}
		}
	}()
	close(l.ready)

	// 2. 保留消息边界，队列满时丢弃新消息。
	for {
		kind, packet, err := conn.Read(ctx)
		if err != nil || kind != ws.MessageBinary {
			return
		}
		select {
		case l.incoming <- packet:
		default:
		}
	}
}

// webVideoProvider 缓存启动时的硬件探测结果，握手无需等待探测。
type webVideoProvider struct {
	video.Provider
	capabilities atomic.Pointer[[]video.Capability]
}

func (p *webVideoProvider) Probe(ctx context.Context) ([]video.Capability, error) {
	if caps := p.capabilities.Load(); caps != nil {
		return *caps, ctx.Err()
	}
	return nil, ctx.Err()
}

// newWebDesktop 配置 Native Session、适应性画面和显示管理权限。
func newWebDesktop(ctx context.Context, desktop *godesktop.Session, auth *webAuth, viewOnly, synthetic bool, fps float64) *webDesktop {
	// 1. 默认开启区域、JPEG 及静止无损画面。
	cfg := session.ServerConfig{
		TrustedStream: true, AllowInput: !viewOnly, AllowClipboard: !viewOnly,
		DisableCursor: synthetic,
		Hybrid:        &session.AdaptiveVideoPolicy{Region: &session.RegionVideoPolicy{}},
		AllowJPEG:     true, Pacing: &session.PacingPolicy{},
		Preview:  session.PreviewConfig{BacklogBytes: 32 << 10},
		VideoFPS: fps, VideoBitrate: 4_000_000,
	}
	if !synthetic {
		caps, err := desktop.Capabilities(ctx)
		cfg.DisableCursor = err != nil || !caps.Cursor
		cfg.Displays = desktop
		cfg.AllowResize = !viewOnly && err == nil && caps.Resize
		cfg.AllowDisplayManagement = cfg.AllowResize
		// 2. 异步探测硬件视频，失败时继续使用默认画面。
		provider := &webVideoProvider{Provider: hwcodec.Provider{}}
		cfg.VideoProvider = provider
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if caps, err := provider.Provider.Probe(probeCtx); err == nil {
				provider.capabilities.Store(&caps)
			}
		}()
	}
	return &webDesktop{desktop: desktop, auth: auth, config: cfg, previewLanes: make(map[previewKey]*previewWebSocketLane), previewRegistered: make(chan struct{})}
}

var _ session.PreviewLane = (*previewWebSocketLane)(nil)
