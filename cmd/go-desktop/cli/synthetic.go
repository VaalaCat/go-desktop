package cli

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
)

type syntheticProvider struct {
	width, height int
	frameInterval time.Duration
}

func (p syntheticProvider) Capabilities(context.Context) (desktop.Capabilities, error) {
	return desktop.Capabilities{Capture: true, Input: true, TextInput: true, Clipboard: true}, nil
}

func (p syntheticProvider) ListDisplays(context.Context) ([]desktop.Display, error) {
	return []desktop.Display{{ID: "synthetic", Name: "Interactive Synthetic Desktop",
		Bounds: image.Rect(0, 0, p.width, p.height), PixelSize: image.Pt(p.width, p.height)}}, nil
}

// Open 创建可交互画布及其帧时钟。
func (p syntheticProvider) Open(ctx context.Context, _ desktop.Spec) (desktop.Desktop, error) {
	// 1. 创建底图和交互区域，发布首帧。
	board, err := frame.New(p.width, p.height, 0)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &syntheticDesktop{
		board: board, cancel: cancel, done: make(chan struct{}), changed: make(chan struct{}),
		clipboardChanged: make(chan struct{}),
		canvas:           image.Rect(16, 64, max(16, p.width-16), max(64, p.height-112)),
		clearButton:      image.Rect(max(0, p.width-148), 10, max(0, p.width-16), 54),
		cursor:           image.Pt(p.width/2, p.height/2),
	}
	s.resetCanvas()
	s.render(time.Now())
	// 2. 按指定帧率刷新画布。
	go func() {
		defer close(s.done)
		timer := time.NewTicker(p.frameInterval)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case tick := <-timer.C:
				s.mu.Lock()
				s.render(tick)
				s.mu.Unlock()
			}
		}
	}()
	return s, nil
}

type syntheticDesktop struct {
	mu                  sync.Mutex
	board               *frame.Buffer
	canvas, clearButton image.Rectangle
	latest              frame.Frame
	changed             chan struct{}
	cancel              context.CancelFunc
	done                chan struct{}
	cursor              image.Point
	trail               []image.Point
	leftDown, drawing   bool
	shiftKeys           uint8
	brushIndex          int
	text                string
	clipboard           desktop.ClipboardSnapshot
	clipboardChanged    chan struct{}
}

func (s *syntheticDesktop) Close() error {
	s.cancel()
	<-s.done
	return nil
}

func (s *syntheticDesktop) Snapshot(ctx context.Context) (frame.Frame, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.latest, s.changed, ctx.Err()
}

func (s *syntheticDesktop) ClipboardSnapshot(ctx context.Context) (desktop.ClipboardSnapshot, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clip := s.clipboard
	clip.Content = clip.Content.Clone()
	return clip, s.clipboardChanged, ctx.Err()
}

func (s *syntheticDesktop) SetClipboard(ctx context.Context, clip desktop.ClipboardContent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clipboard.Content.Text == clip.Text && bytes.Equal(s.clipboard.Content.PNG, clip.PNG) {
		return nil
	}
	s.clipboard = desktop.ClipboardSnapshot{Sequence: s.clipboard.Sequence + 1, Content: clip.Clone()}
	close(s.clipboardChanged)
	s.clipboardChanged = make(chan struct{})
	return nil
}

func (s *syntheticDesktop) TypeText(ctx context.Context, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendText(text)
	return nil
}

// Input 更新画布光标、笔划或文本框。
func (s *syntheticDesktop) Input(ctx context.Context, event desktop.Event) error {
	// 1. 更新光标和鼠标轨迹，处理 Clear 或画笔。
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch event.Kind {
	case desktop.Pointer:
		p, prev := event.Position, s.cursor
		p.X = min(max(p.X, 0), s.board.Width-1)
		p.Y = min(max(p.Y, 0), s.board.Height-1)
		s.cursor = p
		if p != prev {
			if len(s.trail) == 16 {
				copy(s.trail, s.trail[1:])
				s.trail = s.trail[:15]
			}
			s.trail = append(s.trail, prev)
		}
		left := event.Buttons&1 != 0
		if left && !s.leftDown {
			if p.In(s.clearButton) {
				s.resetCanvas()
				s.text, s.trail = "", s.trail[:0]
			} else if p.In(s.canvas) {
				s.drawing = true
				s.brushIndex = (s.brushIndex + 1) % len(brushColors)
				stroke(s.board, s.canvas, p, p, 3, brushColors[s.brushIndex], 255)
			}
		} else if s.drawing && p != prev {
			stroke(s.board, s.canvas, prev, p, 3, brushColors[s.brushIndex], 255)
		}
		s.leftDown, s.drawing = left, left && s.drawing
	case desktop.Key:
		// 2. 应用 Shift，记录可打印键、退格和回车。
		if event.Keysym == 0xffe1 || event.Keysym == 0xffe2 {
			mask := uint8(1 << (event.Keysym - 0xffe1))
			if event.Down {
				s.shiftKeys |= mask
			} else {
				s.shiftKeys &^= mask
			}
			return nil
		}
		if !event.Down {
			return nil
		}
		switch event.Keysym {
		case 0xff08:
			s.text = s.text[:max(0, len(s.text)-1)]
		case 0xff0d, 0xff8d:
			s.appendText("\n")
		default:
			if key := event.Keysym; key >= ' ' && key <= '~' {
				if s.shiftKeys != 0 {
					const unshifted = "abcdefghijklmnopqrstuvwxyz`1234567890-=[]\\;',./"
					const shifted = "ABCDEFGHIJKLMNOPQRSTUVWXYZ~!@#$%^&*()_+{}|:\"<>?"
					if i := strings.IndexByte(unshifted, byte(key)); i >= 0 {
						key = uint32(shifted[i])
					}
				}
				s.appendText(string(rune(key)))
			}
		}
	}
	return nil
}

func (s *syntheticDesktop) appendText(text string) {
	var printable strings.Builder
	for _, ch := range text {
		if ch == '\n' || ch >= ' ' && ch <= '~' {
			printable.WriteByte(byte(ch))
		}
	}
	s.text += printable.String()
	s.text = s.text[max(0, len(s.text)-4096):]
}

const (
	desktopBackground = 0x141e2d
	canvasBackground  = 0x1d2b3c
	canvasGrid        = 0x25384b
	statusBackground  = 0x233348
	textPrimary       = 0xebf4ff
	textSecondary     = 0xaac7e0
	cursorColor       = 0x97e6ff
)

var brushColors = [...]uint32{0x7de2fc, 0xf7ad8f, 0xcda8ff, 0xb8eb9a, 0xffd27e}

func (s *syntheticDesktop) resetCanvas() {
	fill(s.board, s.board.Bounds(), desktopBackground)
	fill(s.board, s.canvas, canvasBackground)
	for y := s.canvas.Min.Y + 16; y < s.canvas.Max.Y; y += 24 {
		for x := s.canvas.Min.X + 16; x < s.canvas.Max.X; x += 24 {
			fill(s.board, image.Rect(x, y, x+1, y+1), canvasGrid)
		}
	}
}

// render 组合画布、状态栏、输入与光标，并发布不可变帧。
func (s *syntheticDesktop) render(now time.Time) {
	// 1. 合成实时状态和标题栏。
	b := s.board.Clone()
	sequence := s.latest.Sequence + 1
	fill(b, image.Rect(0, 0, b.Width, 62), statusBackground)
	title := "go-desktop · Interactive Synthetic Desktop"
	scale := 2
	if b.Width < 660 {
		scale = 1
	}
	bitmapText(b, image.Pt(16, 12), title, scale, textPrimary)
	status := fmt.Sprintf("%dx%d  /  Frame %08d  /  %s  /  Cursor (%d, %d)", b.Width, b.Height, sequence, now.Format("15:04:05"), s.cursor.X, s.cursor.Y)
	bitmapText(b, image.Pt(16, 36), status, scale, textSecondary)
	button := uint32(0x2d4761)
	if s.cursor.In(s.clearButton) {
		button = 0x3d6384
	}
	fill(b, s.clearButton, button)
	bitmapText(b, s.clearButton.Min.Add(image.Pt(12, 15)), "[ Clear ]", 2, textPrimary)

	// 2. 显示输入框及最新的几行文本。
	inputTop := b.Height - 96
	fill(b, image.Rect(16, inputTop, b.Width-16, b.Height-16).Intersect(b.Bounds()), statusBackground)
	bitmapText(b, image.Pt(28, inputTop+12), "Input:", 2, textSecondary)
	columns := max(1, (b.Width-56)/12)
	var lines []string
	for line := range strings.SplitSeq(s.text, "\n") {
		for len(line) > columns {
			lines = append(lines, line[:columns])
			line = line[columns:]
		}
		lines = append(lines, line)
	}
	for i, line := range lines[max(0, len(lines)-2):] {
		bitmapText(b, image.Pt(28, inputTop+34+i*18), line, 2, textPrimary)
	}

	// 3. 绘制渐变轨迹、鼠标指针并唤醒帧读取方。
	for i, p := range s.trail {
		next := s.cursor
		if i+1 < len(s.trail) {
			next = s.trail[i+1]
		}
		stroke(b, b.Bounds(), p, next, 1.5, cursorColor, 12+95*(i+1)/len(s.trail))
	}
	for y, row := range []string{"##", "#o#", "#oo#", "#ooo#", "#oooo#", "#ooooo#", "#ooo####", "#o#o#", "## #o#", "#  #o#", "    ##"} {
		for x, dot := range row {
			if dot == ' ' {
				continue
			}
			ink := uint32(0x102131)
			if dot == 'o' {
				ink = textPrimary
			}
			p := s.cursor.Add(image.Pt(x*2, y*2))
			fill(b, image.Rectangle{Min: p, Max: p.Add(image.Pt(2, 2))}, ink)
		}
	}
	s.latest = frame.Frame{Buffer: b, Sequence: sequence, Time: now}
	close(s.changed)
	s.changed = make(chan struct{})
}

func fill(b *frame.Buffer, rect image.Rectangle, rgb uint32) {
	rect = rect.Intersect(b.Bounds())
	if rect.Empty() {
		return
	}
	first := b.Row(rect.Min.Y, rect.Min.X, rect.Dx())
	for i := 0; i < len(first); i += 4 {
		first[i], first[i+1], first[i+2], first[i+3] = byte(rgb), byte(rgb>>8), byte(rgb>>16), 255
	}
	for y := rect.Min.Y + 1; y < rect.Max.Y; y++ {
		copy(b.Row(y, rect.Min.X, rect.Dx()), first)
	}
}

// stroke 在裁切范围内画圆端点、抗锯齿笔划。
func stroke(b *frame.Buffer, clip image.Rectangle, a, z image.Point, radius float64, rgb uint32, opacity int) {
	// 1. 沿线段按像素步长采样笔尖，混合边缘像素。
	dx, dy := z.X-a.X, z.Y-a.Y
	steps := max(1, int(math.Ceil(math.Hypot(float64(dx), float64(dy)))))
	for i := 0; i <= steps; i++ {
		cx := float64(a.X) + float64(dx)*float64(i)/float64(steps)
		cy := float64(a.Y) + float64(dy)*float64(i)/float64(steps)
		rect := image.Rect(int(math.Floor(cx-radius)), int(math.Floor(cy-radius)), int(math.Ceil(cx+radius))+1, int(math.Ceil(cy+radius))+1).Intersect(clip)
		for y := rect.Min.Y; y < rect.Max.Y; y++ {
			row := b.Row(y, rect.Min.X, rect.Dx())
			for x := rect.Min.X; x < rect.Max.X; x++ {
				coverage := min(1, max(0, radius+0.5-math.Hypot(float64(x)-cx, float64(y)-cy)))
				alpha := int(float64(opacity) * coverage)
				j := (x - rect.Min.X) * 4
				for k := range 3 {
					row[j+k] = byte((int(row[j+k])*(255-alpha) + int(byte(rgb>>(8*k)))*alpha) / 255)
				}
			}
		}
	}
}
