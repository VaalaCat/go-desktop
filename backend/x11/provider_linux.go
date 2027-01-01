//go:build linux && !android

// Package x11 implements an existing X11 root screen with Go XGB, XDamage
// and optional XTEST. It does not create a physical-monitor extension, a
// Wayland output, or a security-isolated session. A caller-owned Xvfb is a
// useful independent X server and native test surface.
package x11

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"net"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/damage"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/framestore"
)

type Options struct {
	FPS        float64
	Display    string // existing X server address, default $DISPLAY; Xauthority respected
	AllowInput bool
	// AllowTemporaryTextKeymap explicitly permits leasing unused X11 keycodes for unmapped Unicode. Requires AllowInput.
	AllowTemporaryTextKeymap bool
	AllowResize              bool // explicit permission to change native single-CRTC XRandR mode
	AllowClipboard           bool // explicit permission to synchronize the system clipboard
	MaxPixels                int
	// Safety refresh is a low-rate fallback for missed child-window notifications.
	// It is not a video frame clock; static content produces no RFB pixel updates.
	SafetyRefresh time.Duration
	// TrustDamage disables safety polling when both XDamage and XFixes are available. Enable explicitly only for reliable local compositors.
	TrustDamage bool
	// CoalesceExpensiveDamage opts into <=1ms aggregation after costly readbacks. Default false favors immediate idle-to-paint latency.
	CoalesceExpensiveDamage bool
}
type Provider struct {
	opt       Options
	targetsMu sync.Mutex
	targets   *targetCatalog
}

func NewProvider(opt Options) *Provider {
	if opt.FPS <= 0 || opt.FPS > 120 {
		opt.FPS = 30
	}
	if opt.Display == "" {
		opt.Display = os.Getenv("DISPLAY")
	}
	if opt.MaxPixels <= 0 {
		opt.MaxPixels = frame.DefaultMaxPixels
	}
	if opt.SafetyRefresh <= 0 {
		opt.SafetyRefresh = time.Second
	}
	return &Provider{opt: opt}
}
func (p *Provider) connect(ctx context.Context) (*xgb.Conn, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if p.opt.Display == "" {
		return nil, fmt.Errorf("x11: DISPLAY is not configured")
	}
	c, e := connectDisplay(ctx, p.opt.Display)
	if e != nil {
		return nil, fmt.Errorf("x11: open authenticated display: %w", e)
	}
	if e = ctx.Err(); e != nil {
		c.Close()
		return nil, e
	}
	return c, nil
}

var localDisplay = regexp.MustCompile(`^:([0-9]+)(?:\.([0-9]+))?$`)

// connectDisplay 优先连接 Linux 本机 X11 的抽象套接字，保留 xgb 的文件连接。
func connectDisplay(ctx context.Context, display string) (*xgb.Conn, error) {
	// 1. 只有 :N 和 :N.M 使用抽象地址，其他 DISPLAY 沿用 xgb。
	parts := localDisplay.FindStringSubmatch(display)
	if parts == nil {
		return xgb.NewConnDisplay(display)
	}
	displayNumber, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("bad display string: %s", display)
	}
	var screen int
	if parts[2] != "" {
		screen, err = strconv.Atoi(parts[2])
		if err != nil {
			return nil, fmt.Errorf("bad display string: %s", display)
		}
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", "@/tmp/.X11-unix/X"+parts[1])
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return xgb.NewConnDisplay(display)
	}

	// 2. 按显示号完成 Xauthority 握手，并补齐 xgb 的屏幕编号。
	protocol, cookie := readLocalDisplayAuthority(parts[1])
	var x *xgb.Conn
	if protocol == "" && cookie == nil {
		x, err = xgb.NewConnNet(conn)
	} else if protocol != "MIT-MAGIC-COOKIE-1" || len(cookie) != 16 {
		err = fmt.Errorf("unsupported auth protocol %s", protocol)
	} else {
		x, err = xgb.NewConnNetWithCookieHex(conn, hex.EncodeToString(cookie))
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	x.DisplayNumber, x.DefaultScreen = displayNumber, screen
	return x, nil
}

// readLocalDisplayAuthority 读取 xgb 会用于本机显示的第一条授权记录。
func readLocalDisplayAuthority(display string) (string, []byte) {
	// 1. 按 xgb 的文件、主机名和显示号选择授权记录。
	host, err := os.Hostname()
	if err != nil {
		return "", nil
	}
	authority := os.Getenv("XAUTHORITY")
	if authority == "" {
		home := os.Getenv("HOME")
		if home == "" {
			return "", nil
		}
		authority = home + "/.Xauthority"
	}
	data, _ := os.ReadFile(authority)
	for len(data) >= 2 {
		family := binary.BigEndian.Uint16(data)
		data = data[2:]
		var fields [4][]byte
		for i := range fields {
			if len(data) < 2 {
				return "", nil
			}
			n := int(binary.BigEndian.Uint16(data))
			data = data[2:]
			if n > len(data) || n > 256 {
				return "", nil
			}
			fields[i], data = data[:n], data[n:]
		}
		if (family == 65535 || family == 256 && string(fields[0]) == host) &&
			(len(fields[1]) == 0 || string(fields[1]) == display) {
			return string(fields[2]), fields[3]
		}
	}
	return "", nil
}

func supported(setup *xproto.SetupInfo, screen *xproto.ScreenInfo) error {
	if setup.ImageByteOrder != xproto.ImageOrderLSBFirst {
		return fmt.Errorf("x11: P1 supports little-endian root images only")
	}
	found := false
	for _, f := range setup.PixmapFormats {
		if f.Depth == screen.RootDepth && f.BitsPerPixel == 32 && f.ScanlinePad == 32 {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("x11: P1 requires 32-bpp root image, depth=%d", screen.RootDepth)
	}
	for _, dep := range screen.AllowedDepths {
		for _, v := range dep.Visuals {
			if v.VisualId == screen.RootVisual && v.Class == xproto.VisualClassTrueColor && v.RedMask == 0xff0000 && v.GreenMask == 0xff00 && v.BlueMask == 0xff {
				return nil
			}
		}
	}
	return fmt.Errorf("x11: unsupported root visual/channel masks")
}
func (p *Provider) Capabilities(ctx context.Context) (desktop.Capabilities, error) {
	conn, e := p.connect(ctx)
	if e != nil {
		return desktop.Capabilities{}, e
	}
	defer conn.Close()
	setup := xproto.Setup(conn)
	s := setup.DefaultScreen(conn)
	if e = supported(setup, s); e != nil {
		return desktop.Capabilities{}, e
	}
	caps := desktop.Capabilities{Capture: true, Cursor: cursorSupported(conn)}
	if p.opt.AllowResize {
		caps.Resize = resizeAvailable(conn, s, p.opt.MaxPixels)
	}
	if p.opt.AllowInput {
		caps.Input = xtest.Init(conn) == nil
		if caps.Input {
			if op, err := xkbOpen(conn); err == nil {
				_, err = xkbNames(conn, op)
				caps.PhysicalKeys = err == nil
				caps.TextInput = true // candidate for currently mapped printable symbols
			}
		}
	}
	if p.opt.AllowClipboard {
		caps.Clipboard = cursorSupported(conn)
	}
	return caps, nil
}
func (p *Provider) ListDisplays(ctx context.Context) ([]desktop.Display, error) {
	c, e := p.connect(ctx)
	if e != nil {
		return nil, e
	}
	defer c.Close()
	setup := xproto.Setup(c)
	haveMonitors := monitorsReady(c)
	out := make([]desktop.Display, 0, len(setup.Roots))
	for i, s := range setup.Roots {
		geo, e := xproto.GetGeometry(c, xproto.Drawable(s.Root)).Reply()
		if e != nil {
			return nil, e
		}
		if geo == nil {
			return nil, fmt.Errorf("x11: missing root geometry")
		}
		size := image.Pt(int(geo.Width), int(geo.Height))
		out = append(out, desktop.Display{ID: strconv.FormatUint(uint64(s.Root), 10), Name: fmt.Sprintf("X11 screen %d (root %#x)", i, s.Root), Bounds: image.Rectangle{Max: size}, PixelSize: size})
		if haveMonitors {
			monitors, e := monitorDisplays(c, s.Root, image.Rectangle{Max: size})
			if e != nil {
				return nil, e
			}
			out = append(out, monitors...)
		}
	}
	return out, nil
}
func (p *Provider) Open(ctx context.Context, spec desktop.Spec) (desktop.Desktop, error) {
	if !spec.Target.Empty() {
		return nil, desktop.ErrUnsupportedTarget
	}
	if spec.Virtual {
		return nil, fmt.Errorf("x11: true virtual monitor creation is not implemented; start an external Xvfb for a separate X server and select DISPLAY")
	}
	if spec.Size != (image.Point{}) {
		return nil, fmt.Errorf("%w: use native enumerated DisplayMode or Resizer", desktop.ErrUnsupportedDisplayMode)
	}
	c, e := p.connect(ctx)
	if e != nil {
		return nil, e
	}
	success := false
	defer func() {
		if !success {
			c.Close()
		}
	}()
	setup := xproto.Setup(c)
	screen := setup.DefaultScreen(c)
	rootID, monitorAtom, monitorSelected, e := parseMonitorID(spec.DisplayID)
	if e != nil {
		return nil, e
	}
	lookupID := spec.DisplayID
	if monitorSelected {
		lookupID = strconv.FormatUint(uint64(rootID), 10)
	}
	if lookupID != "" {
		id, e := strconv.ParseUint(lookupID, 10, 32)
		if e != nil {
			return nil, fmt.Errorf("x11: invalid root ID %q", spec.DisplayID)
		}
		screen = nil
		for i := range setup.Roots {
			if uint64(setup.Roots[i].Root) == id {
				screen = &setup.Roots[i]
				break
			}
		}
		if screen == nil {
			return nil, fmt.Errorf("x11: root %d not found", id)
		}
	}
	if e = supported(setup, screen); e != nil {
		return nil, e
	}
	// Register RandR reply decoders before capture starts; root ConfigureNotify
	// is the lightweight geometry wakeup even when damage trust disables polling.
	haveMonitors := monitorsReady(c)
	var selected *selectedMonitor
	if monitorSelected {
		if !haveMonitors {
			return nil, fmt.Errorf("%w: RandR 1.5 monitor selection", desktop.ErrDisplayModeUnavailable)
		}
		selected = &selectedMonitor{atom: xproto.Atom(monitorAtom)}
	}
	randrWatch := true
	if selected != nil {
		randrWatch = randr.SelectInputChecked(c, screen.Root, randr.NotifyMaskScreenChange|randr.NotifyMaskCrtcChange|randr.NotifyMaskOutputChange|randr.NotifyMaskResourceChange).Check() == nil
	}
	geometryWatch := xproto.ChangeWindowAttributesChecked(c, screen.Root, xproto.CwEventMask, []uint32{xproto.EventMaskStructureNotify}).Check() == nil
	cursorBase, cursorOK := cursorExtension(c)
	if cursorOK {
		cursorOK = xfixes.Init(c) == nil
	}
	damageOK := damage.Init(c) == nil
	var did damage.Damage
	var region xfixes.Region
	if damageOK {
		if _, e = damage.QueryVersion(c, 1, 1).Reply(); e != nil {
			return nil, e
		}
		did, e = damage.NewDamageId(c)
		if e != nil {
			return nil, e
		}
		if e = damage.CreateChecked(c, did, xproto.Drawable(screen.Root), damage.ReportLevelNonEmpty).Check(); e != nil {
			return nil, e
		}
		// XFixes retrieves the actual accumulated damage, not merely the event's
		// bounding area (ReportLevelNonEmpty may coalesce many changes).
		if cursorOK {
			if candidate, err := xfixes.NewRegionId(c); err == nil {
				if xfixes.CreateRegionChecked(c, candidate, nil).Check() == nil {
					region = candidate
				}
			}
		}
	}
	if p.opt.AllowInput {
		if e = xtest.Init(c); e != nil {
			return nil, fmt.Errorf("x11: XTEST requested but unavailable: %w", e)
		}
	}
	life, stop := context.WithCancel(context.Background())
	d := &captured{conn: c, root: screen.Root, monitor: selected, geometryChanged: make(chan struct{}, 1), cursorDisplay: p.opt.Display, cursorEventBase: cursorBase, store: framestore.NewStore(p.opt.MaxPixels), max: p.opt.MaxPixels, refresh: p.opt.SafetyRefresh, interval: time.Duration(float64(time.Second) / p.opt.FPS), damage: did, region: region, stop: stop, done: make(chan struct{})}
	if p.opt.AllowResize && selected == nil {
		d.modeProvider = p
	}
	if !cursorOK {
		d.cursorErr = desktop.ErrCursorUnavailable
	}
	d.shm = newSHM(c, p.opt.Display)
	d.trustDamage = p.opt.TrustDamage && d.region != 0 && geometryWatch && randrWatch
	d.coalesceDamage = p.opt.CoalesceExpensiveDamage
	defer func() {
		if !success {
			d.shm.release(false)
		}
	}()
	if e = d.snapshot(true); e != nil {
		stop()
		return nil, e
	}
	var ctrl *controller
	if p.opt.AllowInput {
		ctrl, e = newController(c, d.root)
		if e != nil {
			stop()
			return nil, e
		}
		ctrl.allowTemporaryTextKeymap = p.opt.AllowTemporaryTextKeymap
	}
	if e = ctx.Err(); e != nil {
		stop()
		return nil, e
	}
	if p.opt.AllowClipboard {
		d.clipboard, e = newClipboard(p, ctx, d.root)
		if e != nil {
			stop()
			return nil, e
		}
	}
	success = true
	go d.pump(life)
	if ctrl != nil {
		return &controlled{captured: d, input: ctrl}, nil
	}
	return d, nil
}

type captured struct {
	monitor         *selectedMonitor
	captureRect     image.Rectangle
	modeProvider    *Provider
	modeMu          sync.Mutex
	modeClosed      bool
	geometryChanged chan struct{}
	shm             *shmReadback
	trustDamage     bool
	coalesceDamage  bool
	clipboard       *clipboardBackend
	cursorMu        sync.Mutex
	cursorDisplay   string
	cursorEventBase byte
	cursor          *cursorTracker
	cursorErr       error
	cursorClosed    bool
	conn            *xgb.Conn
	root            xproto.Window
	damage          damage.Damage
	region          xfixes.Region
	size            image.Point
	store           *framestore.Store
	max             int
	refresh         time.Duration
	interval        time.Duration
	stop            context.CancelFunc
	done            chan struct{}
	once            sync.Once
}

func (d *captured) snapshot(full bool) error {
	err := d.snapshotOnce(full)
	if err != nil {
		if d.monitor != nil {
			return d.snapshotOnce(true)
		}
		if g, ge := xproto.GetGeometry(d.conn, xproto.Drawable(d.root)).Reply(); ge == nil && g != nil && image.Pt(int(g.Width), int(g.Height)) != d.size {
			return d.snapshotOnce(true)
		}
	}
	return err
}
func (d *captured) snapshotOnce(full bool) error {
	var damageRect image.Rectangle
	var damageParts []image.Rectangle
	var subtract damage.SubtractCookie
	var fetch xfixes.FetchRegionCookie
	haveRegion := d.damage != 0 && d.region != 0 && !full
	if d.damage != 0 {
		subtract = damage.SubtractChecked(d.conn, d.damage, 0, d.region)
		if haveRegion {
			fetch = xfixes.FetchRegion(d.conn, d.region)
		}
	} else {
		full = true
	}
	// Requests on one X connection execute in order. Queue all replies before
	// waiting; the later geometry reply also acknowledges checked Subtract.
	geometry := xproto.GetGeometry(d.conn, xproto.Drawable(d.root))
	if haveRegion {
		parts, e := fetch.Reply()
		if e != nil {
			return e
		}
		if parts == nil {
			return fmt.Errorf("x11: missing damage region")
		}
		for _, part := range parts.Rectangles {
			r := image.Rect(int(part.X), int(part.Y), int(part.X)+int(part.Width), int(part.Y)+int(part.Height))
			damageRect = damageRect.Union(r)
			damageParts = append(damageParts, r)
		}
	}
	g, e := geometry.Reply()
	if e != nil {
		return e
	}
	if d.damage != 0 {
		if e = subtract.Check(); e != nil {
			return e
		}
	}
	if g == nil {
		return fmt.Errorf("x11: root geometry unavailable")
	}

	bounds := image.Rect(0, 0, int(g.Width), int(g.Height))
	var monitorEpoch uint64
	if d.monitor != nil {
		published, epoch := d.monitor.state()
		monitorEpoch = epoch
		// Monitor geometry is refreshed on RandR/root configuration events
		// and safety refresh. Routine damage outside the selected monitor
		// must not add a GetMonitors round trip to every ordinary paint.
		if !full && !published.Empty() && usableMonitor(d.captureRect, bounds) {
			bounds = d.captureRect
		} else {
			full = true
			bounds, e = d.monitor.geometry(d.conn, d.root, bounds)
			if e != nil {
				d.monitor.invalidate()
				return e
			}
		}
	}
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > int64(d.max) {
		return fmt.Errorf("x11: selected capture %dx%d exceeds limits", w, h)
	}
	full = full || d.region == 0 || d.captureRect != bounds
	// Coordinate mapping is published only after a successful native read;
	// a failed geometry transition cannot redirect input to unseen pixels.
	remember := func(publish func() error) error {
		// Block coordinate readers across the visual publication. Once a
		// viewer wakes on the new frame, its cursor/input mapping is new too.
		if d.monitor != nil {
			d.monitor.mu.Lock()
			defer d.monitor.mu.Unlock()
		}
		err := publish()
		if err == nil {
			d.captureRect = bounds
			d.size = bounds.Size()
			if d.monitor != nil && d.monitor.epoch == monitorEpoch {
				d.monitor.rect = bounds
			}
		}
		return err
	}
	if full {
		damageRect = bounds
	} else {
		damageRect = damageRect.Intersect(bounds)
		if damageRect.Empty() {
			return nil
		}
		if damageRect.Min.X > 32767 || damageRect.Min.Y > 32767 {
			damageRect = bounds
		}
	}
	// Distant damage islands should not turn into an almost full-screen
	// GetImage. Batch bounded X requests and publish one atomic update.
	if damageRect != bounds {
		if regions := chooseDamageReads(damageParts, bounds, damageRect, d.shm != nil && d.shm.available); len(regions) > 1 {
			patches, e := d.readPatches(regions, bounds.Min)
			if e != nil {
				return e
			}
			return remember(func() error { return d.store.PublishPatches(patches, time.Now()) })
		}
	}
	if pix, ok := d.shm.read(d.root, damageRect); ok {
		if damageRect == bounds {
			return remember(func() error { return d.store.PublishBGRA(pix, w*4, w, h, time.Now()) })
		}
		return remember(func() error {
			return d.store.PublishPatch(pix, damageRect.Dx()*4, damageRect.Sub(bounds.Min), time.Now())
		})
	}
	// XGB's generated GetImage.Reply allocates/copies Data. The checked
	// XGB Cookie already returns one exclusively-owned validated wire message;
	// slice its 32-byte header away and transfer the payload without that copy.
	cookie := xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), int16(damageRect.Min.X), int16(damageRect.Min.Y), uint16(damageRect.Dx()), uint16(damageRect.Dy()), ^uint32(0))
	raw, e := cookie.Cookie.Reply()
	if e != nil {
		return e
	}
	pix, e := imagePayload(raw, damageRect.Dx()*damageRect.Dy()*4)
	if e != nil {
		return e
	}
	if damageRect == bounds {
		return remember(func() error { return d.store.PublishOwnedBGRA(pix, w, h, time.Now()) })
	}
	return remember(func() error { return d.store.PublishOwnedPatch(pix, damageRect.Sub(bounds.Min), time.Now()) })
}
func (d *captured) readPatches(regions []image.Rectangle, origin image.Point) ([]framestore.Patch, error) {
	// For multiple small damage islands, pipeline GetImage replies. Each raw
	// reply owns its allocation; a shared-memory slot would need a copy.
	cookies := make([]xproto.GetImageCookie, len(regions))
	for i, r := range regions {
		cookies[i] = xproto.GetImage(d.conn, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), int16(r.Min.X), int16(r.Min.Y), uint16(r.Dx()), uint16(r.Dy()), ^uint32(0))
	}
	patches := make([]framestore.Patch, 0, len(regions))
	for i, c := range cookies {
		r := regions[i]
		raw, e := c.Cookie.Reply()
		if e != nil {
			return nil, e
		}
		pix, e := imagePayload(raw, r.Dx()*r.Dy()*4)
		if e != nil {
			return nil, e
		}
		patches = append(patches, framestore.Patch{Rect: r.Sub(origin), Pix: pix, Stride: r.Dx() * 4, Owned: true})
	}
	return patches, nil
}
func (d *captured) pump(ctx context.Context) {
	defer close(d.done)
	defer d.monitor.set(image.Rectangle{})
	defer d.shm.release(false)
	notify := make(chan struct{}, 1)
	exit := make(chan struct{})
	go func() {
		defer close(exit)
		for {
			ev, e := d.conn.WaitForEvent()
			if ev == nil && e == nil {
				return
			}
			if d.monitor != nil {
				switch ev.(type) {
				case randr.ScreenChangeNotifyEvent, randr.NotifyEvent:
					d.monitor.invalidate()
					select {
					case d.geometryChanged <- struct{}{}:
					default:
					}
				}
			}
			if ge, ok := ev.(xproto.ConfigureNotifyEvent); ok && ge.Window == d.root {
				d.monitor.invalidate()
				select {
				case d.geometryChanged <- struct{}{}:
				default:
				}
			}
			if de, ok := ev.(damage.NotifyEvent); ok && de.Damage == d.damage {
				select {
				case notify <- struct{}{}:
				default:
				}
			}
		}
	}()
	defer func() { d.conn.Close(); <-exit }()
	var tick <-chan time.Time
	if !d.trustDamage {
		ticker := time.NewTicker(d.refresh)
		defer ticker.Stop()
		tick = ticker.C
	}
	// Coalesce actual XDamage notifications; a low rate safety refresh also
	// catches extensions/compositors that do not propagate child damage.
	last := time.Now()
	var previousCapture time.Duration
	for {
		full := false
		select {
		case <-ctx.Done():
			return
		case <-exit:
			d.store.Fail(fmt.Errorf("x11: connection closed"))
			return
		case <-d.geometryChanged:
			full = true
		case <-tick:
			full = true
		case <-notify:
		}
		gap := d.interval - time.Since(last)
		// After expensive native readbacks, briefly aggregate consecutive
		// XDamage islands (e.g. scroll copy + exposed strip). Do not add
		// delay to cheap/local paints or safety reconciliation. Existing
		// FPS ceiling already coalesces when its gap is positive.
		if d.coalesceDamage && gap <= 0 && !full && d.damage != 0 && previousCapture >= d.interval/4 {
			gap = min(time.Millisecond, d.interval/8)
		}
		if gap > 0 {
			timer := time.NewTimer(gap)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			}
		}
		select {
		case <-notify:
		default:
		}
		last = time.Now()
		if e := d.snapshot(full); e != nil {
			if ctx.Err() == nil {
				d.store.Fail(e)
			}
			return
		}
		previousCapture = time.Since(last)
	}
}
func (d *captured) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	return d.store.Snapshot(ctx)
}
func (d *captured) Close() error {
	d.once.Do(func() {
		d.modeMu.Lock()
		d.modeClosed = true
		d.modeMu.Unlock()
		d.closeCursor()
		d.stop()
		d.clipboard.close()
		d.store.Close()
		d.conn.Close()
		<-d.done
	})
	return nil
}

type controlled struct {
	*captured
	input *controller
	once  sync.Once
	err   error
}

func (d *controlled) Input(ctx context.Context, e desktop.Event) error {
	if e.Kind == desktop.Clipboard {
		if d.clipboard == nil {
			return desktop.ErrUnsupportedInput
		}
		return d.SetClipboard(ctx, desktop.ClipboardContent{Text: e.Text})
	}
	if e.Kind == desktop.Pointer && d.monitor != nil {
		pos, ok := d.monitor.toRoot(e.Position)
		if !ok {
			return desktop.ErrUnsupportedInput
		}
		e.Position = pos
	}
	return d.input.input(ctx, e)
}
func (d *controlled) ResetInput(ctx context.Context) error { return d.input.reset(ctx, false) }
func (d *controlled) Close() error {
	d.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		d.err = errors.Join(d.input.reset(ctx, true), d.captured.Close())
	})
	return d.err
}

var _ desktop.Provider = (*Provider)(nil)
