//go:build darwin && !ios

package darwin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/darwin/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	sc "github.com/go-macos/screencapture"
	"golang.org/x/sys/unix"
)

type macProcessIdentity struct {
	pid  int32
	sec  int64
	usec int32
}

func macProcess(pid int32) (macProcessIdentity, error) {
	p, e := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
	if e != nil || p == nil || p.Proc.P_pid != pid || p.Proc.P_starttime.Sec == 0 {
		return macProcessIdentity{}, desktop.ErrTargetUnavailable
	}
	return macProcessIdentity{pid, p.Proc.P_starttime.Sec, p.Proc.P_starttime.Usec}, nil
}

type macTargetRecord struct {
	target desktop.Target
	window sc.Window
	owner  macProcessIdentity
}
type macTargetRegistry struct {
	mu         sync.Mutex
	records    map[uint32]macTargetRecord
	generation uint64
}

func windowBounds(w sc.Window) image.Rectangle {
	return image.Rect(int(math.Floor(w.Frame.X)), int(math.Floor(w.Frame.Y)), int(math.Ceil(w.Frame.X+w.Frame.W)), int(math.Ceil(w.Frame.Y+w.Frame.H)))
}
func windowSize(w sc.Window, displays []sc.Display) image.Point {
	r := windowBounds(w)
	scale := 1.0
	best := 0
	for _, d := range displays {
		q := image.Rect(int(math.Floor(d.Frame.X)), int(math.Floor(d.Frame.Y)), int(math.Ceil(d.Frame.X+d.Frame.W)), int(math.Ceil(d.Frame.Y+d.Frame.H)))
		over := r.Intersect(q)
		a := over.Dx() * over.Dy()
		if a > best {
			best = a
			scale = d.Scale()
		}
	}
	if scale < 1 || scale > 8 {
		scale = 1
	}
	return image.Pt(int(math.Round(w.Frame.W*scale)), int(math.Round(w.Frame.H*scale)))
}
func newMacRef(generation uint64) (desktop.TargetRef, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return desktop.TargetRef{}, e
	}
	return desktop.TargetRef{Kind: desktop.TargetWindow, ID: "mac-window-" + hex.EncodeToString(b[:]), Generation: generation}, nil
}

// ListTargets enumerates the same explicitly authorized SCK shareable windows
// used by OpenTarget. Process start time distinguishes recycled numeric PIDs.
// No global cursor, clipboard or process-directed keyboard is advertised for
// a window-only grant; CGEventPostToPid cannot prove same-process isolation.
func (p *Provider) ListTargets(ctx context.Context) ([]desktop.Target, error) {
	if e := requireCapture(); e != nil {
		return nil, e
	}
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	content, e := sc.Shareable(ctx)
	if e != nil {
		return nil, e
	}
	old := p.windowTargets.records
	next := make(map[uint32]macTargetRecord)
	out := make([]desktop.Target, 0, len(content.Windows))
	proc := make(map[int32]macProcessIdentity)
	for _, w := range content.Windows {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if w.ID == 0 || w.PID <= 0 || w.Frame.Empty() || w.Layer != 0 {
			continue
		}
		owner, ok := proc[w.PID]
		if !ok {
			owner, e = macProcess(w.PID)
			if e != nil {
				continue
			}
			proc[w.PID] = owner
		}
		bounds, size := windowBounds(w), windowSize(w, content.Displays)
		if bounds.Empty() || size.X <= 0 || size.Y <= 0 || int64(size.X)*int64(size.Y) > int64(p.opt.MaxPixels) {
			continue
		}
		rec, ok := old[w.ID]
		if !ok || rec.owner != owner {
			p.windowTargets.generation++
			ref, e := newMacRef(p.windowTargets.generation)
			if e != nil {
				return nil, e
			}
			rec = macTargetRecord{target: desktop.Target{Ref: ref, GeometryRevision: 1}, owner: owner}
		}
		if rec.target.Bounds != bounds || rec.target.PixelSize != size {
			rec.target.GeometryRevision++
		}
		rec.window = w
		rec.target.Bounds = bounds
		rec.target.PixelSize = size
		rec.target.AppID = fmt.Sprintf("darwin:%d:%d:%d", owner.pid, owner.sec, owner.usec)
		rec.target.AppName = w.AppName
		rec.target.Title = w.Title
		next[w.ID] = rec
		out = append(out, rec.target)
	}
	p.windowTargets.records = next
	sort.Slice(out, func(i, j int) bool { return out[i].Ref.ID < out[j].Ref.ID })
	return out, nil
}
func (p *Provider) windowRecord(ctx context.Context, ref desktop.TargetRef) (macTargetRecord, error) {
	if !ref.Valid() || ref.Kind != desktop.TargetWindow {
		return macTargetRecord{}, desktop.ErrTargetUnavailable
	}
	if _, e := p.ListTargets(ctx); e != nil {
		return macTargetRecord{}, e
	}
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	for _, r := range p.windowTargets.records {
		if r.target.Ref == ref {
			return r, nil
		}
	}
	return macTargetRecord{}, desktop.ErrTargetUnavailable
}

func (p *Provider) invalidateMacRef(ref desktop.TargetRef) {
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	for id, r := range p.windowTargets.records {
		if r.target.Ref == ref {
			delete(p.windowTargets.records, id)
			break
		}
	}
}

// OpenTarget opens only the selected SCWindow. The stream is permanently
// bound to its SCK filter and is never recreated against a numeric window ID
// after loss. The first version preserves a fixed output pixel resolution;
// published native window bounds still track movement/resize.
func (p *Provider) OpenTarget(ctx context.Context, ref desktop.TargetRef) (desktop.Desktop, error) {
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartupTimeout)
	defer cancel()
	r, e := p.windowRecord(ctx, ref)
	if e != nil {
		return nil, e
	}
	config := nativecapture.Options{FPS: p.opt.FPS, MaxPixels: p.opt.MaxPixels, StartupTimeout: p.opt.StartupTimeout, ShowsCursor: false}
	stream, e := nativecapture.OpenWindow(ctx, r.window, r.target.PixelSize, config, p.opt.NativeSurfaces)
	if e != nil {
		return nil, e
	}
	check, e := p.windowRecord(ctx, ref)
	if e != nil || check.owner != r.owner {
		stream.Close()
		return nil, errors.Join(desktop.ErrTargetUnavailable, e)
	}
	life, stop := context.WithCancel(context.Background())
	target := check.target
	target.PixelSize = r.target.PixelSize
	s := &macWindowSource{provider: p, stream: stream, target: target, stop: stop, done: make(chan struct{})}
	go s.watch(life)
	if p.opt.NativeSurfaces {
		return &macWindowNativeSource{macWindowSource: s}, nil
	}
	return s, nil
}

type macWindowSource struct {
	provider *Provider
	stream   nativecapture.CPUStream
	mu       sync.Mutex
	target   desktop.Target
	err      error
	stop     context.CancelFunc
	done     chan struct{}
	once     sync.Once
	closeErr error
}

func (s *macWindowSource) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Target{}, e
	}
	s.mu.Lock()
	t, e := s.target, s.err
	s.mu.Unlock()
	if alive, ok := s.stream.(interface{ Alive() bool }); ok && !alive.Alive() {
		s.provider.invalidateMacRef(t.Ref)
		return desktop.Target{}, desktop.ErrTargetUnavailable
	}
	return t, e
}
func (s *macWindowSource) check(ctx context.Context) error { _, e := s.CurrentTarget(ctx); return e }
func (s *macWindowSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.Frame{}, nil, e
	}
	f, ch, e := s.stream.Snapshot(ctx)
	if e == nil {
		e = s.check(ctx)
	}
	if e != nil {
		return frame.Frame{}, ch, e
	}
	return f, ch, nil
}
func (s *macWindowSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.PixelFrame{}, nil, e
	}
	f, ch, e := s.stream.PixelSnapshot(ctx)
	if e == nil {
		e = s.check(ctx)
	}
	if e != nil {
		return frame.PixelFrame{}, ch, e
	}
	return f, ch, nil
}
func (s *macWindowSource) Backend() string                    { return "ScreenCaptureKit desktop-independent window" }
func (s *macWindowSource) CaptureStats() desktop.CaptureStats { return s.stream.CaptureStats() }
func (s *macWindowSource) CaptureCallbackStats() desktop.CaptureCallbackStats {
	return s.stream.CaptureCallbackStats()
}
func (s *macWindowSource) terminate(e error) {
	s.once.Do(func() { s.mu.Lock(); s.err = e; s.mu.Unlock(); s.stop(); s.closeErr = s.stream.Close() })
}
func (s *macWindowSource) Close() error {
	s.terminate(desktop.ErrTargetUnavailable)
	<-s.done
	return s.closeErr
}
func (s *macWindowSource) watch(ctx context.Context) {
	defer close(s.done)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			old, e := s.CurrentTarget(ctx)
			if e != nil {
				if ctx.Err() == nil {
					s.terminate(e)
				}
				return
			}
			watch, cancel := context.WithTimeout(ctx, 2*time.Second)
			r, e := s.provider.windowRecord(watch, old.Ref)
			cancel()
			if e != nil {
				if ctx.Err() == nil {
					s.provider.invalidateMacRef(old.Ref)
					s.terminate(errors.Join(desktop.ErrTargetUnavailable, e))
				}
				return
			}
			s.mu.Lock()
			r.target.PixelSize = s.target.PixelSize
			s.target = r.target
			s.mu.Unlock()
		}
	}
}

type macWindowNativeSource struct{ *macWindowSource }

func (s *macWindowNativeSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.SurfaceFrame{}, nil, e
	}
	d, ok := s.stream.(frame.SurfaceSource)
	if !ok {
		return frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	f, ch, e := d.SnapshotSurface(ctx)
	if e == nil {
		e = s.check(ctx)
	}
	if e != nil {
		f.Close()
		return frame.SurfaceFrame{}, ch, e
	}
	return f, ch, nil
}
func (s *macWindowNativeSource) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, e
	}
	d, ok := s.stream.(desktop.VisualSource)
	if !ok {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, frame.ErrSurfaceUnavailable
	}
	p, f, ch, e := d.VisualSnapshot(ctx)
	if e == nil {
		e = s.check(ctx)
	}
	if e != nil {
		f.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, e
	}
	return p, f, ch, nil
}

var _ desktop.TargetProvider = (*Provider)(nil)
var _ desktop.TargetSource = (*macWindowSource)(nil)
var _ desktop.PixelSource = (*macWindowSource)(nil)
var _ frame.SurfaceSource = (*macWindowNativeSource)(nil)
var _ desktop.VisualSource = (*macWindowNativeSource)(nil)
