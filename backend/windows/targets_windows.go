//go:build windows && (amd64 || arm64)

package windows

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"sort"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/backend/windows/nativecapture"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	sc "github.com/go-mswin/screencapture"
	w32 "github.com/go-mswin/win32"
	win "golang.org/x/sys/windows"
)

type winOwner struct {
	pid, tid uint32
	created  uint64
	class    string
}

func winOwnerFor(w sc.Window) (winOwner, error) {
	var pid uint32
	tid, e := win.GetWindowThreadProcessId(win.HWND(w.ID), &pid)
	if e != nil || tid == 0 || pid == 0 || pid != uint32(w.PID) {
		return winOwner{}, desktop.ErrTargetUnavailable
	}
	h, e := win.OpenProcess(win.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return winOwner{}, desktop.ErrTargetUnavailable
	}
	defer win.CloseHandle(h)
	var c, ex, k, u win.Filetime
	if e = win.GetProcessTimes(h, &c, &ex, &k, &u); e != nil {
		return winOwner{}, e
	}
	created := uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime)
	if created == 0 {
		return winOwner{}, desktop.ErrTargetUnavailable
	}
	return winOwner{pid, tid, created, w.ClassName}, nil
}

type winTargetRecord struct {
	target desktop.Target
	window sc.Window
	owner  winOwner
}
type winTargetRegistry struct {
	mu         sync.Mutex
	records    map[uint64]winTargetRecord
	generation uint64
}

func winRef(generation uint64) (desktop.TargetRef, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return desktop.TargetRef{}, e
	}
	return desktop.TargetRef{Kind: desktop.TargetWindow, ID: "win-window-" + hex.EncodeToString(b[:]), Generation: generation}, nil
}
func (p *Provider) ListTargets(ctx context.Context) ([]desktop.Target, error) {
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	ws, e := sc.Windows(ctx)
	if e != nil {
		return nil, e
	}
	next := make(map[uint64]winTargetRecord)
	out := make([]desktop.Target, 0, len(ws))
	for _, w := range ws {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		if w.ID == 0 || w.PID <= 0 || w.Minimized || w.Cloaked || w.Bounds.Empty() {
			continue
		}
		owner, e := winOwnerFor(w)
		if e != nil {
			continue
		}
		bounds := image.Rect(w.Bounds.X, w.Bounds.Y, w.Bounds.X+w.Bounds.W, w.Bounds.Y+w.Bounds.H)
		size := bounds.Size()
		if size.X <= 0 || size.Y <= 0 || int64(size.X)*int64(size.Y) > int64(p.opt.MaxPixels) {
			continue
		}
		r, ok := p.windowTargets.records[w.ID]
		if !ok || r.owner != owner {
			p.windowTargets.generation++
			ref, e := winRef(p.windowTargets.generation)
			if e != nil {
				return nil, e
			}
			r = winTargetRecord{target: desktop.Target{Ref: ref, GeometryRevision: 1}, owner: owner}
		}
		if r.target.Bounds != bounds || r.target.PixelSize != size {
			r.target.GeometryRevision++
		}
		r.window = w
		r.target.Bounds = bounds
		r.target.PixelSize = size
		r.target.AppID = fmt.Sprintf("windows:%d:%d", owner.pid, owner.created)
		r.target.AppName = w.AppName
		r.target.Title = w.Title
		// Target-directed Win32 messaging is not SendInput and must not use the
		// global cursor or keyboard focus. Unsupported toolkit actions reject.
		if p.opt.AllowInput {
			r.target.Input = desktop.TargetInputCapabilities{Pointer: true, Keys: true, PhysicalKeys: true, Text: true}
			r.target.InputScope = desktop.InputScopeWindow
		}
		next[w.ID] = r
		out = append(out, r.target)
	}
	p.windowTargets.records = next
	sort.Slice(out, func(i, j int) bool { return out[i].Ref.ID < out[j].Ref.ID })
	return out, nil
}
func (p *Provider) winRecord(ctx context.Context, ref desktop.TargetRef) (winTargetRecord, error) {
	if !ref.Valid() || ref.Kind != desktop.TargetWindow {
		return winTargetRecord{}, desktop.ErrTargetUnavailable
	}
	if _, e := p.ListTargets(ctx); e != nil {
		return winTargetRecord{}, e
	}
	p.windowTargets.mu.Lock()
	defer p.windowTargets.mu.Unlock()
	for _, r := range p.windowTargets.records {
		if r.target.Ref == ref {
			return r, nil
		}
	}
	return winTargetRecord{}, desktop.ErrTargetUnavailable
}
func (p *Provider) invalidateWinRef(r winTargetRecord) {
	p.windowTargets.mu.Lock()
	if old, ok := p.windowTargets.records[r.window.ID]; ok && old.target.Ref == r.target.Ref {
		delete(p.windowTargets.records, r.window.ID)
	}
	p.windowTargets.mu.Unlock()
}

func (p *Provider) OpenTarget(ctx context.Context, ref desktop.TargetRef) (desktop.Desktop, error) {
	ctx, cancel := context.WithTimeout(ctx, p.opt.StartupTimeout)
	defer cancel()
	r, e := p.winRecord(ctx, ref)
	if e != nil {
		return nil, e
	}
	stream, e := nativecapture.OpenWindow(ctx, uintptr(r.window.ID), p.opt.MaxPixels, p.opt.FPS)
	if e != nil {
		return nil, e
	}
	check, e := p.winRecord(ctx, ref)
	if e != nil || check.owner != r.owner || !stream.Alive() {
		stream.Close()
		p.invalidateWinRef(r)
		return nil, errors.Join(desktop.ErrTargetUnavailable, e)
	}
	f, _, e := stream.SnapshotSurface(ctx)
	if e != nil {
		stream.Close()
		return nil, e
	}
	desc, e := f.Surface.Desc()
	f.Close()
	if e != nil {
		stream.Close()
		return nil, e
	}
	check.target.PixelSize = desc.Size
	// Only advertise coordinate input for an exact one-to-one capture bounds
	// mapping; WGC/extended-frame geometry differs for some window styles.
	if desc.Size != check.target.Bounds.Size() {
		check.target.Input.Pointer = false
	}
	life, stop := context.WithCancel(context.Background())
	s := &winWindowSource{provider: p, record: r, stream: stream, target: check.target, stop: stop, done: make(chan struct{})}
	go s.watch(life)
	if p.opt.AllowInput {
		control := &winWindowControl{winWindowSource: s, initial: check.target}
		if p.opt.NativeSurfaces {
			return &winWindowNativeControl{winWindowControl: control}, nil
		}
		return control, nil
	}
	if p.opt.NativeSurfaces {
		return &winWindowNativeSource{s}, nil
	}
	return s, nil
}

type winWindowSource struct {
	provider *Provider
	record   winTargetRecord
	stream   *nativecapture.WindowCapture
	mu       sync.Mutex
	target   desktop.Target
	err      error
	stop     context.CancelFunc
	done     chan struct{}
	once     sync.Once
	closeErr error
}

func (s *winWindowSource) CurrentTarget(ctx context.Context) (desktop.Target, error) {
	if e := ctx.Err(); e != nil {
		return desktop.Target{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stream.Alive() {
		return desktop.Target{}, desktop.ErrTargetUnavailable
	}
	return s.target, s.err
}
func (s *winWindowSource) check(ctx context.Context) error { _, e := s.CurrentTarget(ctx); return e }
func (s *winWindowSource) observe(size image.Point) {
	s.mu.Lock()
	if s.target.PixelSize != size {
		s.target.PixelSize = size
		s.target.GeometryRevision++
		s.target.Input = desktop.TargetInputCapabilities{}
		s.target.InputScope = desktop.InputScopeNone
	}
	s.mu.Unlock()
}
func (s *winWindowSource) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	p, ch, e := s.PixelSnapshot(ctx)
	if e != nil {
		return frame.Frame{}, ch, e
	}
	return p.Materialize(), ch, nil
}
func (s *winWindowSource) PixelSnapshot(ctx context.Context) (frame.PixelFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.PixelFrame{}, nil, e
	}
	f, ch, e := s.stream.PixelSnapshot(ctx)
	if e == nil && f.Buffer != nil {
		s.observe(f.Buffer.Bounds().Size())
		e = s.check(ctx)
	}
	if e != nil {
		return frame.PixelFrame{}, ch, e
	}
	return f, ch, nil
}
func (s *winWindowSource) Backend() string                    { return s.stream.Backend() }
func (s *winWindowSource) CaptureStats() desktop.CaptureStats { return s.stream.CaptureStats() }
func (s *winWindowSource) CaptureCallbackStats() desktop.CaptureCallbackStats {
	return s.stream.CaptureCallbackStats()
}
func (s *winWindowSource) terminate(e error, lost bool) {
	s.once.Do(func() {
		s.mu.Lock()
		s.err = e
		s.target.Input = desktop.TargetInputCapabilities{}
		s.target.InputScope = desktop.InputScopeNone
		s.mu.Unlock()
		if lost {
			s.provider.invalidateWinRef(s.record)
		}
		s.stop()
		s.closeErr = s.stream.Close()
	})
}
func (s *winWindowSource) Close() error {
	s.terminate(desktop.ErrTargetUnavailable, !s.stream.Alive())
	<-s.done
	return s.closeErr
}
func (s *winWindowSource) watch(ctx context.Context) {
	defer close(s.done)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !s.stream.Alive() {
				s.terminate(desktop.ErrTargetUnavailable, true)
				return
			}
			// The capture's exact item Closed event plus direct HWND/process
			// geometry avoids a system-wide window enumeration per stream tick.
			r, e := liveWinRecord(s.record)
			if e != nil || r.owner != s.record.owner {
				if ctx.Err() == nil {
					s.terminate(errors.Join(desktop.ErrTargetUnavailable, e), true)
				}
				return
			}
			s.mu.Lock()
			old := s.target
			r.target.PixelSize = old.PixelSize
			r.target.Title = w32.GetWindowText(w32.HWND(r.window.ID))
			r.target.GeometryRevision = old.GeometryRevision
			r.target.Input = old.Input
			r.target.InputScope = old.InputScope
			if r.target.Bounds != old.Bounds {
				r.target.GeometryRevision++
				if r.target.Bounds.Size() != old.Bounds.Size() {
					r.target.Input = desktop.TargetInputCapabilities{}
					r.target.InputScope = desktop.InputScopeNone
				}
			}
			s.target = r.target
			s.mu.Unlock()
		}
	}
}

type winWindowNativeSource struct{ *winWindowSource }

func (s *winWindowNativeSource) SnapshotSurface(ctx context.Context) (frame.SurfaceFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.SurfaceFrame{}, nil, e
	}
	f, ch, e := s.stream.SnapshotSurface(ctx)
	if e == nil {
		if d, de := f.Surface.Desc(); de == nil {
			s.observe(d.Size)
		} else {
			e = de
		}
		if e == nil {
			e = s.check(ctx)
		}
	}
	if e != nil {
		f.Close()
		return frame.SurfaceFrame{}, ch, e
	}
	return f, ch, nil
}
func (s *winWindowNativeSource) VisualSnapshot(ctx context.Context) (frame.PixelFrame, frame.SurfaceFrame, <-chan struct{}, error) {
	if e := s.check(ctx); e != nil {
		return frame.PixelFrame{}, frame.SurfaceFrame{}, nil, e
	}
	p, f, ch, e := s.stream.VisualSnapshot(ctx)
	if e == nil && p.Buffer != nil {
		s.observe(p.Buffer.Bounds().Size())
		e = s.check(ctx)
	}
	if e != nil {
		f.Close()
		return frame.PixelFrame{}, frame.SurfaceFrame{}, ch, e
	}
	return p, f, ch, nil
}

var _ desktop.TargetProvider = (*Provider)(nil)
var _ desktop.TargetSource = (*winWindowSource)(nil)
var _ desktop.PixelSource = (*winWindowSource)(nil)
var _ frame.SurfaceSource = (*winWindowNativeSource)(nil)
var _ desktop.VisualSource = (*winWindowNativeSource)(nil)
