// Package interaction provides an opt-in, deterministic desktop interaction
// benchmark shared by Native Session, RFB and RDP tests. It models a terminal
// beside moving photographic content, not physical capture or a real TCP/IP
// loss emulator. Host input must reach the fixture before a glyph appears.
package interaction

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/backend/memory"
	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/testlink"
	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

const (
	Width        = 800
	Height       = 600
	keys         = 20
	motionFrames = 100
)

var (
	bounds       = image.Rect(0, 0, Width, Height)
	textROI      = image.Rect(15, 53, 312, 560)
	videoROI     = image.Rect(328, 80, 784, 528)
	foreground   = color.RGBA{R: 230, G: 235, B: 240, A: 255}
	background   = color.RGBA{R: 23, G: 28, B: 36, A: 255}
	ErrNoPicture = errors.New("no picture available")
)

type Picture struct {
	Pixels   *frame.Buffer // valid until next Receive
	Sequence uint64        // zero when standard wire has no acquisition sequence
	Mode     string        // exact, jpeg, video, etc.
}
type Peer struct {
	Receive func(context.Context) (Picture, error)
	Send    func(context.Context, desktop.Event) error
	Close   func()
}

// Open establishes the actual protocol over the caller-owned stream.
// The fixture, rather than the adapter, owns desktop and link lifetime.
type Open func(context.Context, *memory.Desktop, net.Conn, net.Conn) (Peer, error)

type InputSample struct {
	Index                                                      int
	OfferedMS, AppliedMS, PublishedMS, VisibleMS, ExactGlyphMS float64
}
type FrameSample struct {
	AtMS                float64
	Sequence            uint64
	Mode                string
	VisibleGlyphs       int
	ExactGlyphs         int
	TextPSNR, VideoPSNR *float64
}
type Report struct {
	Mode                                           string
	Resolution                                     string
	Pictures                                       []FrameSample
	Inputs                                         []InputSample
	DownBytes, UpBytes, DownQueuePeak, UpQueuePeak int64
	FinalAgeMS                                     float64
	FinalExact                                     bool
}
type state struct{ motion, typed int }
type observation struct {
	state state
	at    time.Time
	hash  [32]byte
}

type scene struct {
	photo image.Image
	base  *image.RGBA
}

func label(dst *image.RGBA, p image.Point, s string, col color.Color) {
	d := font.Drawer{Dst: dst, Src: image.NewUniform(col), Face: basicfont.Face7x13, Dot: fixed.P(p.X, p.Y)}
	d.DrawString(s)
}
func fill(dst *image.RGBA, r image.Rectangle, c color.Color) {
	stddraw.Draw(dst, r, image.NewUniform(c), image.Point{}, stddraw.Src)
}
func newScene() (*scene, error) {
	f, e := os.Open(filepath.Join(runtime.GOROOT(), "src", "image", "testdata", "video-001.jpeg"))
	if e != nil {
		return nil, e
	}
	defer f.Close()
	photo, e := jpeg.Decode(f)
	if e != nil {
		return nil, e
	}
	im := image.NewRGBA(bounds)
	fill(im, bounds, color.RGBA{40, 47, 57, 255})
	fill(im, image.Rect(0, 0, Width, 36), color.RGBA{51, 62, 75, 255})
	label(im, image.Pt(15, 24), "Workspace / terminal + video preview", foreground)
	fill(im, textROI, background)
	label(im, image.Pt(23, 72), "project/desktop $ go test ./...", foreground)
	for i, v := range []string{"ok  desktop/session", "ok  frame/geometry", "ok  transport/stream", "ok  desktop/input", "PASS", "", "Edit a command while video plays:"} {
		label(im, image.Pt(23, 96+18*i), v, foreground)
	}
	label(im, image.Pt(23, 254), "$", foreground)
	label(im, image.Pt(328, 68), "Video preview / moving photo", foreground)
	label(im, image.Pt(328, 551), "Local fixture   |   20 fps", foreground)
	return &scene{photo: photo, base: im}, nil
}

func key(i int) uint32           { return uint32('a' + i%26) }
func cell(i int) image.Rectangle { return image.Rect(38+7*i, 243, 45+7*i, 256) }

func (s *scene) render(st state) (*frame.Buffer, error) {
	im := image.NewRGBA(bounds)
	copy(im.Pix, s.base.Pix)
	for i := 0; i < st.typed; i++ {
		label(im, image.Pt(cell(i).Min.X, 254), string(rune(key(i))), foreground)
	}
	// Pan a zoomed, photographic source. Every sample contains a new moving
	// region; text outside it changes only in response to actual input.
	pb := s.photo.Bounds()
	cropW, cropH := pb.Dx()*3/4, pb.Dy()*3/4
	xmax, ymax := pb.Dx()-cropW, pb.Dy()-cropH
	triangle := func(i, rangeN int) int {
		if rangeN <= 0 {
			return 0
		}
		m := i % (2 * rangeN)
		if m > rangeN {
			return 2*rangeN - m
		}
		return m
	}
	x, y := pb.Min.X+triangle(st.motion*3, xmax), pb.Min.Y+triangle(st.motion*2, ymax)
	draw.BiLinear.Scale(im, videoROI, s.photo, image.Rect(x, y, x+cropW, y+cropH), stddraw.Src, nil)
	out, e := frame.New(Width, Height, 0)
	if e != nil {
		return nil, e
	}
	for j := 0; j < len(im.Pix); j += 4 {
		out.Pix[j], out.Pix[j+1], out.Pix[j+2], out.Pix[j+3] = im.Pix[j+2], im.Pix[j+1], im.Pix[j], 255
	}
	return out, nil
}
func squared(a, b *frame.Buffer, r image.Rectangle) uint64 {
	var n uint64
	for y := r.Min.Y; y < r.Max.Y; y++ {
		aa, bb := a.Row(y, r.Min.X, r.Dx()), b.Row(y, r.Min.X, r.Dx())
		for i := 0; i < len(aa); i++ {
			if i%4 == 3 {
				continue
			}
			d := int64(aa[i]) - int64(bb[i])
			n += uint64(d * d)
		}
	}
	return n
}
func quality(a, b *frame.Buffer, r image.Rectangle) float64 {
	s := squared(a, b, r)
	if s == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/(float64(s)/float64(r.Dx()*r.Dy()*3)))
}
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// Run measures independent timestamps: offered input, actual source-side
// application, published source pixels, first recognizable glyph and exact
// glyph. A fast input ACK with a stale displayed picture is not success.
func Run(t *testing.T, mode string, open Open) Report {
	t.Helper()
	s, e := newScene()
	if e != nil {
		t.Fatal(e)
	}
	initial, e := s.render(state{})
	if e != nil {
		t.Fatal(e)
	}
	glyphs, e := s.render(state{typed: keys})
	if e != nil {
		t.Fatal(e)
	}
	var glyphEnergy [keys]uint64
	for i := range keys {
		glyphEnergy[i] = squared(initial, glyphs, cell(i))
		if glyphEnergy[i] == 0 {
			t.Fatal("missing glyph", i)
		}
	}
	source, e := memory.NewOwned(initial)
	if e != nil {
		t.Fatal(e)
	}
	defer source.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()
	downGood := testlink.Profile{BitsPerSecond: 20_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}
	upGood := testlink.Profile{BitsPerSecond: 5_000_000, Delay: 15 * time.Millisecond, Jitter: 3 * time.Millisecond}
	a, b, link := testlink.Pair(ctx, downGood, upGood)
	defer link.Close()
	peer, e := open(ctx, source, a, b)
	if e != nil {
		t.Fatal(e)
	}
	defer peer.Close()
	initialHash := sha256.Sum256(initial.Pix)
	for {
		p, e := peer.Receive(ctx)
		if errors.Is(e, ErrNoPicture) && ctx.Err() == nil {
			continue
		}
		if e != nil {
			t.Fatal("initial picture", e)
		}
		if p.Pixels != nil && p.Pixels.Bounds() == bounds && sha256.Sum256(p.Pixels.Pix) == initialHash {
			break
		}
	}
	start := time.Now()
	report := Report{Mode: mode, Resolution: "800x600", Inputs: make([]InputSample, keys)}
	for i := range keys {
		report.Inputs[i] = InputSample{Index: i, AppliedMS: -1, PublishedMS: -1, VisibleMS: -1, ExactGlyphMS: -1}
	}
	weakDown := testlink.Profile{BitsPerSecond: 1_000_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
	weakUp := testlink.Profile{BitsPerSecond: 256_000, Delay: 80 * time.Millisecond, Jitter: 20 * time.Millisecond}
	link.Set(weakDown, weakUp)
	var mu sync.Mutex
	obs := []observation{{}, {state{}, start, initialHash}} // index = source sequence
	complete := false
	finalHash := [32]byte{}
	finalAt := time.Time{}
	offered := make([]time.Time, keys)
	tasks := make(chan desktop.Event, keys*2)
	sent := make(chan error, 1)
	generated := make(chan error, 1)
	go func() {
		defer close(tasks)
		timer := time.NewTimer(180 * time.Millisecond)
		defer timer.Stop()
		for i := range keys {
			select {
			case <-ctx.Done():
				generated <- ctx.Err()
				return
			case <-timer.C:
			}
			mu.Lock()
			offered[i] = time.Now()
			report.Inputs[i].OfferedMS = ms(offered[i].Sub(start))
			mu.Unlock()
			tasks <- desktop.Event{Kind: desktop.Key, Keysym: key(i), Down: true}
			tasks <- desktop.Event{Kind: desktop.Key, Keysym: key(i), Down: false}
			if i+1 < keys {
				timer.Reset(time.Until(start.Add(time.Duration(i+2) * 180 * time.Millisecond)))
			}
		}
		generated <- nil
	}()
	go func() {
		for ev := range tasks {
			if e := peer.Send(ctx, ev); e != nil {
				sent <- e
				return
			}
		}
		sent <- nil
	}()
	producer := make(chan error, 1)
	go func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		st := state{}
		events := 0
		publish := func(input int) error {
			f, e := s.render(st)
			if e != nil {
				return e
			}
			now := time.Now()
			o := observation{st, now, sha256.Sum256(f.Pix)}
			mu.Lock()
			obs = append(obs, o)
			if input >= 0 {
				report.Inputs[input].PublishedMS = ms(now.Sub(start))
			}
			mu.Unlock()
			if e = source.PublishOwned(f); e != nil {
				return e
			}
			return nil
		}
		stalled := false
		for st.motion < motionFrames || events < keys*2 {
			select {
			case <-ctx.Done():
				producer <- ctx.Err()
				return
			case ev := <-source.Events():
				i := events / 2
				if i >= keys || ev.Kind != desktop.Key || ev.Keysym != key(i) || ev.Down != (events%2 == 0) {
					producer <- fmt.Errorf("unexpected input %d: %v", events, ev)
					return
				}
				events++
				if ev.Down {
					now := time.Now()
					mu.Lock()
					report.Inputs[i].AppliedMS = ms(now.Sub(start))
					mu.Unlock()
					st.typed++
					if e := publish(i); e != nil {
						producer <- e
						return
					}
				}
			case <-tick.C:
				if st.motion == motionFrames {
					continue
				}
				st.motion++
				if !stalled && st.motion >= 35 {
					stall := weakDown
					stall.StallUntil = time.Now().Add(500 * time.Millisecond)
					link.Set(stall, weakUp)
					stalled = true
				}
				if e := publish(-1); e != nil {
					producer <- e
					return
				}
			}
		}
		mu.Lock()
		complete = true
		finalHash = obs[len(obs)-1].hash
		finalAt = obs[len(obs)-1].at
		mu.Unlock()
		producer <- nil
	}()
	var lastHash [32]byte
	for {
		p, e := peer.Receive(ctx)
		now := time.Now()
		if errors.Is(e, ErrNoPicture) && ctx.Err() == nil {
			mu.Lock()
			done := complete && lastHash == finalHash
			at := finalAt
			mu.Unlock()
			if done {
				report.FinalExact = true
				report.FinalAgeMS = ms(now.Sub(at))
				break
			}
			continue
		}
		if e != nil {
			t.Fatal("picture", e)
		}
		if p.Pixels == nil || p.Pixels.Bounds() != bounds {
			t.Fatal("unexpected picture dimensions")
		}
		lastHash = sha256.Sum256(p.Pixels.Pix)
		mu.Lock()
		vis, exact := 0, 0
		for i := range keys {
			// Glyphs remain in the terminal after typing. A later frame may
			// prove multiple responses, but cannot prove an unapplied key.
			if report.Inputs[i].AppliedMS < 0 {
				continue
			}
			err := squared(p.Pixels, glyphs, cell(i))
			if err*4 <= glyphEnergy[i] {
				vis++
				if report.Inputs[i].VisibleMS < 0 {
					report.Inputs[i].VisibleMS = ms(now.Sub(start))
				}
			}
			if err == 0 {
				exact++
				if report.Inputs[i].ExactGlyphMS < 0 {
					report.Inputs[i].ExactGlyphMS = ms(now.Sub(start))
				}
			}
		}
		match := observation{}
		seq := p.Sequence
		if seq > 0 && seq < uint64(len(obs)) {
			match = obs[seq]
		} else if seq == 0 {
			for i := len(obs) - 1; i > 0; i-- {
				if obs[i].hash == lastHash {
					seq = uint64(i)
					match = obs[i]
					break
				}
			}
		}
		done := complete && lastHash == finalHash
		at := finalAt
		mu.Unlock()
		sample := FrameSample{AtMS: ms(now.Sub(start)), Sequence: seq, Mode: p.Mode, VisibleGlyphs: vis, ExactGlyphs: exact}
		if !match.at.IsZero() {
			if match.hash == lastHash {
				v1, v2 := 99.0, 99.0
				sample.TextPSNR = &v1
				sample.VideoPSNR = &v2
			} else {
				reference, e := s.render(match.state)
				if e != nil {
					t.Fatal(e)
				}
				v1, v2 := quality(p.Pixels, reference, textROI), quality(p.Pixels, reference, videoROI)
				sample.TextPSNR = &v1
				sample.VideoPSNR = &v2
			}
		}
		report.Pictures = append(report.Pictures, sample)
		if done {
			report.FinalExact = true
			report.FinalAgeMS = ms(now.Sub(at))
			break
		}
	}
	if e := <-producer; e != nil {
		t.Fatal(e)
	}
	if e := <-generated; e != nil {
		t.Fatal(e)
	}
	if e := <-sent; e != nil {
		t.Fatal(e)
	}
	for _, i := range report.Inputs {
		if i.AppliedMS < i.OfferedMS || i.PublishedMS < i.AppliedMS || i.VisibleMS < i.PublishedMS || i.ExactGlyphMS < i.PublishedMS {
			t.Fatalf("missing or unordered response %+v", i)
		}
	}
	report.DownBytes, report.UpBytes = link.Bytes()
	report.DownQueuePeak, report.UpQueuePeak = link.QueuePeak()
	if !report.FinalExact || report.DownQueuePeak > testlink.QueueChunks || report.UpQueuePeak > testlink.QueueChunks {
		t.Fatal("final exact or bounded transport failed")
	}
	if path := os.Getenv("GO_DESKTOP_INTERACTION_JSON"); path != "" {
		f, e := os.Create(path + "-" + mode + ".json")
		if e != nil {
			t.Fatal(e)
		}
		e = json.NewEncoder(f).Encode(report)
		f.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	t.Logf("%s: %d pictures, %d visible/exact glyph responses, %d down bytes, final age %.1fms", mode, len(report.Pictures), keys, report.DownBytes, report.FinalAgeMS)
	return report
}
