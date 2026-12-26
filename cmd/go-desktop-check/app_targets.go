package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"image"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

// Only child processes created by the diagnostic are selected, by a random
// exact-title nonce. A capture failure never triggers a display fallback. The
// unified archive includes statuses/digests, not raw window pixels.
type appTargetReport struct {
	Capture, Input, Pointer, Independent, Lifecycle, Scope string
	Captures                                               []captureInfo
	Error                                                  string `json:"error,omitempty"`
}
type ownedApp struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	lines  chan string
	done   chan struct{}
	once   sync.Once
}

func startOwnedApp(ctx context.Context, title, color string) (*ownedApp, error) {
	life, cancel := context.WithCancel(ctx)
	exe, e := os.Executable()
	if e != nil {
		cancel()
		return nil, e
	}
	cmd := exec.CommandContext(life, exe, "--owned-app-fixture", title, color)
	out, e := cmd.StdoutPipe()
	if e != nil {
		cancel()
		return nil, e
	}
	cmd.Stderr = os.Stderr
	if e = cmd.Start(); e != nil {
		cancel()
		return nil, e
	}
	a := &ownedApp{cmd: cmd, cancel: cancel, lines: make(chan string, 32), done: make(chan struct{})}
	go func() {
		defer close(a.done)
		defer close(a.lines)
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			select {
			case a.lines <- scanner.Text():
			case <-life.Done():
			}
		}
		_ = cmd.Wait()
	}()
	ready, cancelReady := context.WithTimeout(ctx, 8*time.Second)
	defer cancelReady()
	if e = a.wait(ready, "READY"); e != nil {
		a.close()
		return nil, e
	}
	return a, nil
}
func (a *ownedApp) wait(ctx context.Context, want string) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case v, ok := <-a.lines:
			if !ok {
				return errors.New("owned fixture stopped")
			}
			if v == want {
				return nil
			}
		}
	}
}
func (a *ownedApp) close() { a.once.Do(func() { a.cancel(); <-a.done }) }
func findOwnedTarget(ctx context.Context, p desktop.TargetProvider, title string) (desktop.Target, error) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		targets, e := p.ListTargets(ctx)
		if e != nil {
			return desktop.Target{}, e
		}
		var matched []desktop.Target
		for _, v := range targets {
			if v.Ref.Kind == desktop.TargetWindow && v.Title == title {
				matched = append(matched, v)
			}
		}
		if len(matched) == 1 {
			return matched[0], nil
		}
		if len(matched) > 1 {
			return desktop.Target{}, errors.New("ambiguous owned fixture title")
		}
		select {
		case <-ctx.Done():
			return desktop.Target{}, ctx.Err()
		case <-t.C:
		}
	}
}
func marker(b frame.PixelReader, red bool) bool {
	if b == nil {
		return false
	}
	r := b.Bounds()
	if r.Dx() < 32 || r.Dy() < 32 {
		return false
	}
	x, y := r.Min.X+r.Dx()/2, r.Min.Y+r.Dy()/2
	match := 0
	for dy := -8; dy < 8; dy++ {
		row := b.Row(y+dy, x-8, 16)
		if len(row) != 64 {
			return false
		}
		for i := 0; i < len(row); i += 4 {
			bl, gr, re := int(row[i]), int(row[i+1]), int(row[i+2])
			if red && re > 150 && re > gr+60 && re > bl+60 || !red && gr > 130 && gr > re+55 && gr > bl+55 {
				match++
			}
		}
	}
	return match >= 230
}
func fixtureFrame(ctx context.Context, d desktop.Desktop, red bool) (frame.PixelFrame, error) {
	for {
		f, ch, e := desktop.ReadPixels(ctx, d)
		if e != nil {
			return frame.PixelFrame{}, e
		}
		if marker(f.Buffer, red) {
			return f, nil
		}
		select {
		case <-ctx.Done():
			return frame.PixelFrame{}, errors.New("owned window marker absent or wrong captured target")
		case <-ch:
		}
	}
}
func appProbe(ctx context.Context, out string, saveScreen bool) (r appTargetReport) {
	r = appTargetReport{Capture: "not run", Input: "not run", Pointer: "not run", Independent: "not run", Lifecycle: "not run"}
	fail := func(stage string, e error) appTargetReport { r.Error = stage + ": " + e.Error(); return r }
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	provider, e := platform(true, false, false, false)
	if e != nil {
		return fail("provider", e)
	}
	if inventory, ok := provider.(desktop.TargetInventoryCloser); ok {
		defer inventory.CloseTargets()
	}
	p, ok := provider.(desktop.TargetProvider)
	if !ok {
		r.Capture = "unsupported: native window target backend unavailable"
		return r
	}
	var nonce [8]byte
	if _, e = rand.Read(nonce[:]); e != nil {
		return fail("fixture nonce", e)
	}
	title := "go-desktop owned app " + hex.EncodeToString(nonce[:])
	a, e := startOwnedApp(ctx, title+" A", "red")
	if e != nil {
		return fail("create fixture A", e)
	}
	defer a.close()
	b, e := startOwnedApp(ctx, title+" B", "green")
	if e != nil {
		return fail("create fixture B", e)
	}
	defer b.close()
	ta, e := findOwnedTarget(ctx, p, title+" A")
	if e != nil {
		return fail("find fixture A", e)
	}
	tb, e := findOwnedTarget(ctx, p, title+" B")
	if e != nil || ta.Ref == tb.Ref {
		return fail("find fixture B", errors.Join(desktop.ErrTargetUnavailable, e))
	}
	da, e := p.OpenTarget(ctx, ta.Ref)
	if e != nil {
		return fail("open scoped A", e)
	}
	defer da.Close()
	db, e := p.OpenTarget(ctx, tb.Ref)
	if e != nil {
		return fail("open scoped B", e)
	}
	defer db.Close()
	fa, e := fixtureFrame(ctx, da, true)
	if e != nil {
		return fail("capture A while B overlaps", e)
	}
	fb, e := fixtureFrame(ctx, db, false)
	if e != nil {
		return fail("capture B", e)
	}
	r.Capture = "PASS: independently captured exact owned red/green window markers"
	if saveScreen {
		for _, v := range []struct {
			name string
			f    frame.PixelFrame
		}{{"owned-app-A.png", fa}, {"owned-app-B.png", fb}} {
			ci, e := writePNG(out, v.name, v.f.Materialize().Buffer)
			if e != nil {
				return fail("owned screenshot", e)
			}
			r.Captures = append(r.Captures, ci)
		}
	}
	inputSource := da
	ts, ok := da.(desktop.TargetSource)
	if !ok {
		return fail("target metadata", desktop.ErrTargetUnavailable)
	}
	meta, e := ts.CurrentTarget(ctx)
	if e != nil {
		return fail("target metadata", e)
	}
	// A public process-directed route is only allowed via an exact owned App
	// grant; an ordinary Window grant remains capture-only where appropriate.
	if !meta.Input.Keys && !meta.Input.PhysicalKeys {
		if app, yes := provider.(desktop.ApplicationTargetProvider); yes {
			all, e := p.ListTargets(ctx)
			if e == nil {
				for _, g := range desktop.GroupApplications(all) {
					for _, w := range g.Windows {
						if w.Ref == ta.Ref {
							if d, e := app.OpenApplicationTarget(ctx, g.Ref, ta.Ref); e == nil {
								inputSource = d
								defer d.Close()
								if ts, ok := d.(desktop.TargetSource); ok {
									meta, _ = ts.CurrentTarget(ctx)
								}
							}
							break
						}
					}
				}
			}
		}
	}
	switch meta.InputScope {
	case desktop.InputScopeApplication:
		r.Scope = "application-directed (not independent between sibling windows)"
	case desktop.InputScopeWindow:
		r.Scope = "window-directed"
	default:
		r.Scope = "capture-only"
	}
	before, known := foregroundWitness()
	var delivered bool
	if meta.Input.PhysicalKeys {
		if k, ok := inputSource.(desktop.PhysicalKeySink); ok {
			if e = k.KeyPhysical(ctx, desktop.KeyUsageA, true); e == nil {
				e = k.KeyPhysical(ctx, desktop.KeyUsageA, false)
			}
			if e == nil {
				wait, cancel := context.WithTimeout(ctx, 3*time.Second)
				e = a.wait(wait, "KEY")
				cancel()
				delivered = e == nil
			}
		}
	} else if meta.Input.Keys {
		if k, ok := inputSource.(desktop.InputSink); ok {
			e = k.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a', Down: true})
			if e == nil {
				e = k.Input(ctx, desktop.Event{Kind: desktop.Key, Keysym: 'a'})
			}
			if e == nil {
				wait, cancel := context.WithTimeout(ctx, 3*time.Second)
				e = a.wait(wait, "KEY")
				cancel()
				delivered = e == nil
			}
		}
	}
	if delivered {
		r.Input = "PASS: fixture A received targeted key event"
	} else if meta.Input.Keys || meta.Input.PhysicalKeys {
		r.Input = "not confirmed: target-directed input not observed by fixture"
		if e != nil {
			r.Input += ": " + e.Error()
		}
	} else {
		r.Input = "unsupported: no public target input route"
	}
	pointerDelivered := false
	if meta.Input.Pointer {
		if sink, ok := inputSource.(desktop.InputSink); ok {
			pos := image.Pt(meta.PixelSize.X/2, meta.PixelSize.Y/2)
			e = sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: pos, Buttons: 1})
			up := sink.Input(ctx, desktop.Event{Kind: desktop.Pointer, Position: pos})
			if e == nil && up == nil {
				wait, stop := context.WithTimeout(ctx, 3*time.Second)
				pointerDelivered = a.wait(wait, "POINTER") == nil
				stop()
			}
		}
		if pointerDelivered {
			r.Pointer = "PASS: fixture A received targeted pointer event"
		} else {
			r.Pointer = "not confirmed: target-directed pointer event not observed by fixture"
			if e != nil {
				r.Pointer += ": " + e.Error()
			}
		}
	} else {
		r.Pointer = "unsupported: no public target pointer route"
	}
	if delivered || pointerDelivered {
		after, k := foregroundWitness()
		if known && k && before == after {
			r.Independent = "PASS: physical cursor and foreground unchanged during observed targeted input"
		} else {
			r.Independent = "not confirmed: foreground/cursor witness unavailable or changed"
		}
	}
	a.close()
	deadline, cancelLost := context.WithTimeout(ctx, 4*time.Second)
	defer cancelLost()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		_, e = ts.CurrentTarget(deadline)
		if deadline.Err() != nil {
			return fail("closed target still live", deadline.Err())
		}
		if errors.Is(e, desktop.ErrTargetUnavailable) {
			break
		}
		if e != nil {
			return fail("target lifecycle", e)
		}
		select {
		case <-deadline.Done():
			return fail("closed target still live", deadline.Err())
		case <-tick.C:
		}
	}
	if d, e := p.OpenTarget(ctx, ta.Ref); e == nil {
		d.Close()
		return fail("stale target unexpectedly opened", desktop.ErrTargetUnavailable)
	} else if !errors.Is(e, desktop.ErrTargetUnavailable) {
		return fail("stale target reopen", e)
	}
	if _, e = fixtureFrame(ctx, db, false); e != nil {
		return fail("sibling affected by target close", e)
	}
	r.Lifecycle = "PASS: closed target invalidated; other fixture unaffected"
	return r
}
