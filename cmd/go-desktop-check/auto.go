package main

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/internal/checkpattern"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

type autoReport struct {
	Capture, GPU, CaptureSurface, NativeVideo, Cursor, Clipboard, Input string
	MultiCodec, NativeMultiCodec                                        string
	MagentaPixels, NewMagentaPixels, TransitionPixels, ResumePixels     int
	ResumeAfterIdle                                                     bool
	NativeDirty                                                         *captureProbeReport `json:"native_dirty,omitempty"`
	AppTargets                                                          *appTargetReport    `json:"app_targets,omitempty"`
	NativeReadback                                                      *captureProbeReport `json:"native_readback,omitempty"`
}

// Run only the synthetic children, with no platform initialization or
// screen/clipboard/input consent required. The same report format is retained.
func runGPUOnly(ctx context.Context, out string, r *report, gpu func(context.Context, string, string, []string) string, multi func(context.Context, string) (string, string)) {
	a := &autoReport{Capture: "not run: GPU-only", CaptureSurface: "not run: GPU-only", NativeVideo: "not run: GPU-only", Cursor: "not run: GPU-only", Clipboard: "not run: GPU-only", Input: "not run: GPU-only"}
	r.Mode = "synthetic GPU only"
	r.Automatic = a
	r.Clipboard, r.Cursor, r.Input, r.NativeInput = a.Clipboard, a.Cursor, a.Input, a.Input
	fmt.Println("go-desktop · 仅 GPU 合成验收（不采集屏幕、不操作键鼠或剪贴板、不联网、不上传）")
	a.GPU = gpu(ctx, out, "gpu-synthetic", nil)
	a.MultiCodec, a.NativeMultiCodec = multi(ctx, out)
	r.Result = "synthetic GPU diagnostics complete; inspect separate results"
	fmt.Printf("\nGPU: %s\n多编码 Session: %s\n多编码原生 GPU: %s\n", displayCheckStatus(a.GPU), displayCheckStatus(a.MultiCodec), displayCheckStatus(a.NativeMultiCodec))
}

// One explicit consent after display selection. Full mode automatically
// tests safe terminal input and clipboard; read-only mode never injects.
// No real desktop pixels are written in normal auto mode.
func runAuto(ctx context.Context, in *bufio.Reader, out string, r *report, extended, saveScreen bool) (ret error) {
	a := &autoReport{Capture: "not run", GPU: "not run", MultiCodec: "not run", NativeMultiCodec: "not run", CaptureSurface: "not run", NativeVideo: "not run", Cursor: "not run", Clipboard: "skipped (opt-in)", Input: "skipped (opt-in)"}
	r.Automatic = a
	r.Clipboard = a.Clipboard
	r.Cursor = a.Cursor
	fmt.Println("go-desktop · 一键验收（不联网、不安装、不上传）")
	fmt.Println("请把终端窗口放在要测试的显示器上并保持可见，关闭其他私人窗口和通知。程序会自动变换测试色块，不需要手工打字或切换窗口。")
	s := desktop.Spec{}
	screenApproved, runSynthetic := false, true
	portalSelected := false
	// Synthetic GPU and independently selected native surface diagnostic run even
	// if the CPU capture stage fails. This preserves evidence from each stage.
	defer func() {
		if ctx.Err() != nil || !runSynthetic {
			return
		}
		if screenApproved && extended && !portalSelected {
			result := appProbe(ctx, out, saveScreen)
			a.AppTargets = &result
			fmt.Printf("App/窗口验收: %s / %s / %s / %s / %s\n", result.Capture, result.Input, result.Pointer, result.Independent, result.Lifecycle)
			if result.Error != "" {
				fmt.Println("App 验收详情:", result.Error)
			}
		}
		a.GPU = runGPUChild(ctx, out, "gpu-synthetic", nil)
		a.MultiCodec, a.NativeMultiCodec = runMultiCodecChild(ctx, out)
		if portalSelected {
			a.CaptureSurface = "not run: Portal PipeWire CPU capture; native surface unavailable"
			a.NativeVideo = a.CaptureSurface
		} else if screenApproved && !s.Virtual && r.DisplayID != "" {
			args := []string{"--native-session", "--display", r.DisplayID}
			switch runtime.GOOS {
			case "darwin", "windows":
				a.NativeVideo = runGPUChild(ctx, out, "gpu-native-session", args)
			case "linux":
				// Only select a render node automatically if the selection is
				// unambiguous. Never guess between GPUs.
				if strings.EqualFold(os.Getenv("XDG_SESSION_TYPE"), "wayland") || os.Getenv("WAYLAND_DISPLAY") != "" {
					nodes, _ := filepath.Glob("/dev/dri/renderD*")
					if len(nodes) == 1 {
						a.NativeVideo = runGPUChild(ctx, out, "gpu-native-session", append(args, "--dmabuf-render-node", nodes[0]))
					} else {
						a.NativeVideo = "not run: Wayland native video requires one explicitly selected render node"
					}
				} else {
					a.NativeVideo = "not run: X11 native DMA-BUF capture unavailable"
				}
			default:
				a.NativeVideo = "not run: unsupported platform"
			}
			if strings.HasPrefix(a.NativeVideo, "PASS") {
				a.CaptureSurface = "covered by native Session diagnostic"
			} else if runtime.GOOS == "darwin" {
				// Preserve independent failure evidence; older RFB native
				// route distinguishes a protocol regression from capture.
				a.CaptureSurface = runGPUChild(ctx, out, "gpu-native-rfb", []string{"--native-rfb", "--display", r.DisplayID, "--auto-pattern"})
			} else {
				a.CaptureSurface = "inspect independent native Session result"
			}
		} else {
			a.CaptureSurface = "not run: no approved existing display"
			a.NativeVideo = a.CaptureSurface
		}
		fmt.Println("\n验收汇总（完整细节写入报告）")
		for _, row := range []struct{ label, value string }{{"画面", a.Capture}, {"光标", a.Cursor}, {"键鼠", a.Input}, {"物理键/中文", r.NativeInput}, {"剪贴板", a.Clipboard}, {"合成 GPU", a.GPU}, {"多编码 Session", a.MultiCodec}, {"多编码原生 GPU", a.NativeMultiCodec}, {"原生 GPU Session", a.NativeVideo}} {
			fmt.Printf("  %-18s %s\n", row.label, displayCheckStatus(row.value))
		}

		if ret == nil && a.Capture == "PASS" {
			if strings.HasPrefix(a.Input, "PASS") && strings.HasPrefix(a.Clipboard, "PASS") && strings.HasPrefix(a.Cursor, "PASS") {
				r.Result = "PASS automatic capture, input, cursor and clipboard; inspect independent App/window and GPU results"
			} else {
				r.Result = "PASS automatic capture; inspect separate input, clipboard, cursor, App/window and GPU results"
			}
		}
	}()
	r.Before, ret = list(ctx)
	if ret != nil {
		return ret
	}
	if !r.Before.Caps.Capture {
		return errors.New("未获得屏幕录制权限或当前无可用图形会话；请授权本程序/终端后重试")
	}
	portalSelected = r.Before.SelectionRequired
	if portalSelected {
		fmt.Println("Wayland Portal 由系统授权窗口选择实际屏幕，不会预先列出屏幕编号。请在弹窗中选择当前测试终端所在屏幕。")
		consent := "输入 y 同意只读捕获和色块验证，不保存桌面截图；回车取消: "
		if extended {
			consent = "输入 y 同意单次系统授权及安全的测试终端内键鼠验证（剪贴板自动测试跳过）；输入 r 只读；回车取消: "
		}
		if saveScreen {
			consent = "显式保存本地完整桌面截图（不放入 ZIP）。" + consent
		}
		raw, e := prompt(ctx, in, consent)
		if e != nil {
			runSynthetic = false
			return e
		}
		switch strings.ToLower(raw) {
		case "y", "yes":
		case "r":
			extended = false
		default:
			runSynthetic = false
			return errors.New("cancelled before capture")
		}
		r.Mode = "portal consent-selected existing display"
		r.Backend = "Portal/PipeWire"
		// The request deliberately has no display ID. It is completed by the
		// compositor's UI; never substitute an output guessed from topology.
	} else {
		if len(r.Before.Displays) == 0 {
			return errors.New("no displays")
		}
		for i, d := range r.Before.Displays {
			fmt.Printf("%d. %s · %dx%d\n", i+1, d.Name, d.PixelSize.X, d.PixelSize.Y)
		}
		if supportsVirtual() {
			fmt.Println("v. 创建 1280×720 虚拟扩展屏（需将此终端移到新屏；不创建独立会话）")
		}
		consent := "输入屏幕序号即同意捕获该屏幕并开始只读测试，不保存桌面截图；回车取消: "
		if extended {
			consent = "输入屏幕序号即同意完整自动测试（画面、测试终端内全局键鼠、X11 临时未用键码（正常退出恢复）、暂时替换并安全恢复剪贴板、两个程序自建的 App 测试窗口）。输入 r+序号只读；回车取消: "
		}
		if saveScreen {
			if extended {
				consent = "输入屏幕序号即同意完整自动测试（包括两个自建 App 测试窗口）并本地保存桌面及测试窗口截图（不会放进 ZIP）；r+序号限制为只读截图；回车取消: "
			} else {
				consent = "输入屏幕序号即同意捕获并本地保存三张完整桌面截图（不会放进回传 ZIP）；回车取消: "
			}
		}
		raw, e := prompt(ctx, in, consent)
		if e != nil {
			runSynthetic = false
			return e
		}
		if extended && strings.HasPrefix(strings.ToLower(raw), "r") {
			extended = false
			raw = strings.TrimSpace(raw[1:])
		}
		if raw == "v" && supportsVirtual() {
			s.Virtual = true
			s.Size = image.Pt(1280, 720)
			r.Mode = "virtual extended display"
		} else {
			if raw == "" {
				runSynthetic = false
				return errors.New("cancelled before capture")
			}
			i, e := strconv.Atoi(raw)
			if e != nil || i < 1 || i > len(r.Before.Displays) {
				runSynthetic = false
				return errors.New("invalid display selection")
			}
			s.DisplayID = r.Before.Displays[i-1].ID
			r.DisplayID = s.DisplayID
			r.Mode = "existing display"
		}
	}
	restore, e := checkpattern.Prepare()
	if e != nil {
		return fmt.Errorf("自动色块验证需要可见的交互式终端；请勿重定向终端输出: %w", e)
	}
	defer restore()
	screenApproved = true
	// On Windows keep DXGI primary and on Mac align the default CPU test
	// with the already verified GPU configuration: embedded cursor, no
	// concurrent AppKit cursor sampler. Test independent cursor afterwards.
	cursor := runtime.GOOS != "windows" && runtime.GOOS != "darwin"
	var p desktop.Provider
	var caps desktop.Capabilities
	portalInput := false
	if portalSelected {
		p, caps, portalInput, e = preparePortalCheck(ctx, extended)
		cursor = caps.Cursor
		a.Clipboard = "skipped: Portal does not preserve original clipboard owner/all formats"
		r.Clipboard = a.Clipboard
	} else {
		p, e = platform(false, s.Virtual, false, cursor)
		if e == nil {
			caps, e = p.Capabilities(ctx)
		}
		if e == nil && cursor && !caps.Cursor {
			cursor = false
			p, e = platform(false, s.Virtual, false, false)
		}
	}
	if e != nil {
		return e
	}
	d, usedFallback, e := openAutoDesktop(ctx, p, s, !portalSelected && cursor && !s.Virtual)
	if usedFallback {
		a.Cursor = "unavailable (independent mode failed to open)"
		cursor = false
	}

	if e != nil {
		a.Capture = "FAIL open"
		if portalSelected {
			runSynthetic = false
		}
		return e
	}
	defer func() {
		ret = errors.Join(ret, d.Close())
		r.CloseStats = callbackStats(d)
		lc, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r.After, _ = list(lc)
		if s.Virtual && r.DisplayID != "" && !contains(r.After, r.DisplayID) && r.After.Caps.Capture {
			r.Lifecycle = "PASS virtual display disappeared"
		}
	}()
	if x, ok := d.(interface{ Backend() string }); ok {
		r.Backend = x.Backend()
	}
	r.Active, r.ActiveEnumeration, e = activeListing(ctx, p, s, r.Before)
	if e != nil {
		return e
	}
	if portalSelected {
		r.Active.Caps = caps
	}
	if s.Virtual {
		for _, v := range r.Active.Displays {
			if !contains(r.Before, v.ID) {
				if r.DisplayID != "" {
					return errors.New("more than one new display")
				}
				r.DisplayID = v.ID
			}
		}
		if r.DisplayID == "" {
			return errors.New("new virtual display not found")
		}
		if _, e = prompt(ctx, in, "请将终端窗口移到新屏幕，回车开始: "); e != nil {
			return e
		}
	}
	if !portalSelected && !contains(r.Active, r.DisplayID) {
		return errors.New("selected display disappeared")
	}
	// Poll independent cursor immediately before/after the automatic pattern.
	prior := autoCursor(ctx, d)
	fmt.Println("正在自动验证 RFB 实际画面…")
	captureErr := autoCapture(ctx, d, r, out, saveScreen)
	if captureErr != nil {
		a.Capture = "FAIL: " + captureErr.Error()
	} else {
		a.Capture = "PASS"
	}
	if cursor {
		next := autoCursor(ctx, d)
		switch {
		case next.Shape == nil:
			a.Cursor = "not confirmed (no visible independent shape)"
		case prior.Shape != nil && prior.Position != next.Position:
			a.Cursor = "PASS shape + position changed"
		default:
			a.Cursor = "PASS shape; position movement not observed"
		}
		r.Cursor = a.Cursor
	} else if !s.Virtual && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") {
		if e := d.Close(); e != nil {
			a.Cursor = "not tested: primary close failed"
			if runtime.GOOS == "darwin" {
				a.NativeReadback = &captureProbeReport{Result: "not tested: primary close failed", Error: e.Error()}
			}
		} else {
			if ctx.Err() == nil {
				if captureErr == nil || runtime.GOOS == "windows" {
					a.NativeDirty = probeNativeDirty(ctx, s)
					if a.NativeDirty != nil {
						fmt.Printf("原生脏区候选: %s\n", a.NativeDirty.Result)
					}
				}
				if captureErr != nil && (runtime.GOOS == "darwin" || runtime.GOOS == "windows") {
					a.NativeReadback = probeNativeReadback(ctx, s)
					if a.NativeReadback != nil {
						fmt.Printf("原生 surface CPU 精确回读复测: %s\n", a.NativeReadback.Result)
					}
				}
			}
			a.Cursor = separateCursorCheck(ctx, s)
		}
		r.Cursor = a.Cursor
	} else if a.Cursor == "not run" {
		if portalSelected {
			a.Cursor = "not confirmed: Portal did not advertise independent cursor metadata"
		} else {
			a.Cursor = "unsupported / separate backend"
		}
		r.Cursor = a.Cursor
	}
	// Optional extended checks are one extra mode, same selected display and
	// report. They explicitly disclose input and clipboard side effects.
	if portalSelected {
		// One compositor-approved session. Do not reopen after refusal or
		// for additional tests. Input runs only after the visible fixture was
		// verified and only inside the existing raw terminal safety checks.
		if extended && portalInput && captureErr == nil {
			ret = errors.Join(ret, autoInput(ctx, in, d, r))
			a.Input = r.Input
			a.Cursor = r.Cursor
		} else if extended {
			a.Input = "skipped: Portal input unavailable or visible capture not verified"
			r.Input = a.Input
		}
	} else if extended && !s.Virtual {
		if e := d.Close(); e != nil {
			return errors.Join(captureErr, ret, e)
		}
		r.Clipboard = "not requested"
		r.Input = "not requested"
		extraErr := runExtended(ctx, in, out, r, s)
		a.Clipboard = r.Clipboard
		a.Input = r.Input
		a.Cursor = r.Cursor
		ret = errors.Join(ret, extraErr)
	}
	return errors.Join(captureErr, ret)
}

// Preflight is read-only: no consent UI has been opened yet. If optional
// remote input capability is missing, choose capture-only before Open, not
// after the user's grant or denial.
func preparePortalCheck(ctx context.Context, input bool) (desktop.Provider, desktop.Capabilities, bool, error) {
	p, e := portalCheckProvider(input)
	if e != nil {
		return nil, desktop.Capabilities{}, false, e
	}
	c, e := p.Capabilities(ctx)
	if input && (e != nil || !c.Input) {
		if ctx.Err() != nil {
			return nil, desktop.Capabilities{}, false, ctx.Err()
		}
		input = false
		p, e = portalCheckProvider(false)
		if e != nil {
			return nil, desktop.Capabilities{}, false, e
		}
		c, e = p.Capabilities(ctx)
	}
	return p, c, input && c.Input, e
}
func openAutoDesktop(ctx context.Context, p desktop.Provider, s desktop.Spec, allowCursorFallback bool) (desktop.Desktop, bool, error) {
	d, e := p.Open(ctx, s)
	if e == nil || !allowCursorFallback {
		return d, false, e
	}
	// Direct native providers only: Portal callers explicitly disable this
	// retry, since opening another session would request new consent.
	fallback, e2 := platform(false, false, false, false)
	if e2 != nil {
		return nil, true, errors.Join(e, e2)
	}
	d, e2 = fallback.Open(ctx, s)
	return d, true, e2
}

func autoCursor(ctx context.Context, d desktop.Desktop) desktop.Cursor {
	src, ok := d.(desktop.CursorSource)
	if !ok {
		return desktop.Cursor{}
	}
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	v, _, e := src.CursorSnapshot(c)
	if e != nil || v.Validate() != nil || !v.Visible {
		return desktop.Cursor{}
	}
	return v
}

func autoCapture(ctx context.Context, d desktop.Desktop, r *report, out string, saveScreen bool) (ret error) {
	c, p := net.Pipe()
	defer c.Close()
	defer p.Close()
	session, cancel := context.WithCancel(ctx)
	defer cancel()
	server := rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, ReadOnly: true, MaxViewers: 1})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(session, p) }()
	defer func() {
		cancel()
		c.Close()
		p.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			ret = errors.Join(ret, errors.New("RFB shutdown timed out"))
		}
	}()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	client, e := rfb.Connect(session, c, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		return e
	}
	defer client.Close()
	c.SetDeadline(time.Time{})
	_ = recordSource(ctx, d, r, "before automatic fixture")
	baseline, e := waitFixture(ctx, c, client, func(f *frame.Buffer) bool { return f != nil })
	if e != nil {
		return fmt.Errorf("fixture baseline not captured: %w", e)
	}
	checkpattern.Begin(os.Stdout)
	active := true
	end := func() {
		if active {
			checkpattern.End(os.Stdout)
			active = false
		}
	}
	defer end()
	var a, b, resumed *frame.Buffer
	checkpattern.Paint(os.Stdout, checkpattern.Magenta)
	a, e = waitFixture(ctx, c, client, func(f *frame.Buffer) bool {
		return checkpattern.Introduced(baseline, f, checkpattern.Magenta) >= checkpattern.MinimumPixels
	})
	if e != nil {
		end()
		_ = recordSource(ctx, d, r, "magenta timeout")
		return fmt.Errorf("fixture A not observed (stalled source or terminal not visible): %w", e)
	}
	r.Automatic.MagentaPixels = checkpattern.Count(a, checkpattern.Magenta)
	r.Automatic.NewMagentaPixels = checkpattern.Introduced(baseline, a, checkpattern.Magenta)
	_ = recordSourceQuiet(ctx, d, r, "fixture A observed")
	// Source/digest is sampled without printing over an active fixture.
	checkpattern.Paint(os.Stdout, checkpattern.Green)
	b, e = waitFixture(ctx, c, client, func(f *frame.Buffer) bool {
		return checkpattern.IntroducedTransition(baseline, a, f, checkpattern.Magenta, checkpattern.Green) >= checkpattern.MinimumPixels
	})
	_ = recordSourceQuiet(ctx, d, r, "fixture B observed or timeout")
	if e != nil {
		end()
		_ = recordSource(ctx, d, r, "after B failure")
		return fmt.Errorf("fixture B not observed at same coordinates: %w", e)
	}
	r.Automatic.TransitionPixels = checkpattern.IntroducedTransition(baseline, a, b, checkpattern.Magenta, checkpattern.Green)
	// Screen remains unchanged without issuing RFB requests. Native streams
	// may still callback (cursor, compositor, other windows); do not wrongly
	// require zero source frames. Require newly captured C after the pause.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(1500 * time.Millisecond):
	}
	_ = recordSourceQuiet(ctx, d, r, "idle before C")
	var idleSeq uint64
	idleObserved := false
	if n := len(r.SourceSamples); n > 0 && r.SourceSamples[n-1].Label == "idle before C" {
		idleSeq = r.SourceSamples[n-1].Sequence
		idleObserved = true
	}
	checkpattern.Paint(os.Stdout, checkpattern.Cyan)
	resumed, e = waitFixture(ctx, c, client, func(f *frame.Buffer) bool {
		return checkpattern.Between(b, f, checkpattern.Green, checkpattern.Cyan) >= checkpattern.MinimumPixels
	})
	_ = recordSourceQuiet(ctx, d, r, "fixture C observed or timeout")
	end()
	_ = recordSource(ctx, d, r, "after automatic fixture")
	if e != nil {
		return fmt.Errorf("fixture C not observed after idle: %w", e)
	}
	n := len(r.SourceSamples)
	if idleObserved && n >= 2 && r.SourceSamples[n-2].Label == "fixture C observed or timeout" && r.SourceSamples[n-2].Sequence <= idleSeq {
		return errors.New("source sequence did not advance after idle fixture change")
	}
	r.Automatic.ResumePixels = checkpattern.Between(b, resumed, checkpattern.Green, checkpattern.Cyan)
	r.Automatic.ResumeAfterIdle = true
	r.Changed = true
	if saveScreen {
		for i, f := range []*frame.Buffer{a, b, resumed} {
			v, e := writePNG(out, fmt.Sprintf("fixture-%d.png", i+1), f)
			if e != nil {
				return e
			}
			r.Captures = append(r.Captures, v)
		}
	}
	fmt.Printf("RFB PASS: %d pixels changed from magenta to green, %d green to cyan after idle at the same coordinates\n", r.Automatic.TransitionPixels, r.Automatic.ResumePixels)
	return nil
}
func waitFixture(ctx context.Context, c net.Conn, client *rfb.Client, match func(*frame.Buffer) bool) (*frame.Buffer, error) {
	deadline := time.Now().Add(7 * time.Second)
	defer c.SetDeadline(time.Time{})
	c.SetDeadline(deadline)
	for time.Now().Before(deadline) {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		info := client.Info()
		if e := client.Request(image.Rect(0, 0, info.Width, info.Height), false); e != nil {
			return nil, e
		}
		u, e := client.ReadUpdate()
		if e != nil {
			return nil, e
		}
		if !u.Resized && match(u.Buffer) {
			return u.Buffer.Clone(), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, context.DeadlineExceeded
}

func runGPUChild(ctx context.Context, out, name string, args []string) string {
	exe, e := os.Executable()
	if e != nil {
		return "not run: " + e.Error()
	}
	bin := "go-desktop-gpu-check"
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	path := filepath.Join(filepath.Dir(exe), bin)
	if _, e = os.Stat(path); e != nil {
		return "not installed in this package"
	}
	folder := filepath.Join(out, name)
	args = append([]string{"--output-dir", folder}, args...)
	fmt.Printf("\n正在运行 %s…\n", name)
	cc, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cc, path, args...)
	cmd.Stdout = os.Stdout
	var diagnostic gpuErrorProbe
	cmd.Stderr = io.MultiWriter(os.Stderr, &diagnostic)
	e = cmd.Run()
	if (name == "gpu-capture" || name == "gpu-native-rfb" || name == "gpu-native-session") && e != nil {
		checkpattern.End(os.Stdout)
	}
	var v struct {
		Result, Error, Stage string
		NativeSurface        struct{ Result, Error string }
		NativeRegion         struct{ Result, Error, Stage string }
	}
	data, readErr := os.ReadFile(filepath.Join(folder, "report.json"))
	if readErr == nil && json.Unmarshal(data, &v) == nil && v.Result != "" {
		if e != nil {
			detail := v.Error
			if v.NativeRegion.Error != "" {
				detail += "; ROI: " + v.NativeRegion.Error
			}
			return gpuFailureSummary(v.Result, detail, v.Stage, e, diagnostic.kind())
		}
		if name == "gpu-synthetic" {
			summary := v.Result
			if v.NativeSurface.Error != "" {
				summary += "; native lease: " + v.NativeSurface.Error
			} else if v.NativeSurface.Result != "" {
				summary += "; native lease: " + v.NativeSurface.Result
			}
			if v.NativeRegion.Error != "" {
				summary += "; ROI not verified: " + v.NativeRegion.Error + " (" + v.NativeRegion.Stage + ")"
			} else if v.NativeRegion.Result != "" {
				summary += "; ROI: " + v.NativeRegion.Result
			}
			return summary
		}
		return v.Result
	}
	if e != nil {
		return gpuFailureSummary("", "", "", e, diagnostic.kind())
	}
	return "incomplete (missing report)"
}

// The optional SDK binary performs this test on synthesized frames only. A
// driver lacking an encoder is explicitly skipped; the same JSON stays in
// the single auto-report archive rather than requiring extra user commands.
func runMultiCodecChild(ctx context.Context, out string) (string, string) {
	fail := func(s string) (string, string) { return s, s }
	exe, e := os.Executable()
	if e != nil {
		return fail(e.Error())
	}
	name := "go-desktop"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(filepath.Dir(exe), name)
	if _, e = os.Stat(path); e != nil {
		return fail("not installed in this package")
	}
	cc, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cc, path, "video-check")
	cmd.Stderr = os.Stderr
	data, runErr := cmd.Output()
	type diagnostic struct{ Codec, Result, Error, Mode string }
	var report struct {
		Result, NativeResult string
		Codecs, NativeCodecs []diagnostic
	}
	if len(data) > 64<<10 || json.Unmarshal(data, &report) != nil || report.Result == "" || len(report.Codecs) > 5 || len(report.NativeCodecs) > 5 {
		if runErr != nil {
			return fail("not verified: " + runErr.Error())
		}
		return fail("not verified: invalid multi-codec report")
	}
	folder := filepath.Join(out, "multi-codec")
	if e = os.MkdirAll(folder, 0700); e != nil {
		return fail("not verified: " + e.Error())
	}
	if e = os.WriteFile(filepath.Join(folder, "report.json"), data, 0600); e != nil {
		return fail("not verified: " + e.Error())
	}
	describe := func(result string, ds []diagnostic) string {
		if result == "" {
			return "not run: legacy diagnostic"
		}
		var parts []string
		for _, c := range ds {
			m := ""
			if c.Mode != "" {
				m = " (" + c.Mode + ")"
			}
			parts = append(parts, c.Codec+" "+c.Result+m)
		}
		return result + "; " + strings.Join(parts, ", ")
	}
	cpu, native := describe(report.Result, report.Codecs), describe(report.NativeResult, report.NativeCodecs)
	if runErr != nil && strings.HasPrefix(report.Result, "PASS") && (report.NativeResult == "" || strings.HasPrefix(report.NativeResult, "PASS")) {
		return fail("not verified: unexpected process exit " + runErr.Error())
	}
	return cpu, native
}

// Only JSON report files created by known diagnostics are included. No desktop
// pixels, clipboard data, arbitrary logs or files from the target are archived.
func archiveReports(out string) (string, error) {
	path := out + ".zip"
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return "", e
	}
	zw := zip.NewWriter(f)
	success := false
	defer func() {
		if !success {
			_ = os.Remove(path)
		}
	}()
	for _, name := range []string{"report.json", "gpu-synthetic/report.json", "gpu-capture/report.json", "gpu-native-rfb/report.json", "gpu-native-session/report.json", "multi-codec/report.json"} {
		p := filepath.Join(out, filepath.FromSlash(name))
		src, err := os.Open(p)
		if errors.Is(err, os.ErrNotExist) && name != "report.json" {
			continue
		}
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			return "", err
		}
		dst, err := zw.Create(name)
		if err == nil {
			_, err = io.Copy(dst, src)
		}
		err = errors.Join(err, src.Close())
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			return "", err
		}
	}
	if e = errors.Join(zw.Close(), f.Close()); e != nil {
		return "", e
	}
	success = true
	return path, nil
}

// runExtended consumes the original full-test consent. It does not ask the
// user to prepare an editor, enter test strings, or approve separate steps.
func runExtended(ctx context.Context, in *bufio.Reader, _ string, r *report, s desktop.Spec) (ret error) {
	p, e := autoInputProvider(true, true, true)
	if e != nil {
		return e
	}
	caps, e := p.Capabilities(ctx)
	if e != nil {
		return e
	}
	p, e = autoInputProvider(caps.Input, caps.Clipboard, caps.Cursor)
	if e != nil {
		return e
	}
	d, e := p.Open(ctx, s)
	if e != nil {
		return e
	}
	defer func() { ret = errors.Join(ret, d.Close()) }()
	if caps.Clipboard {
		ret = errors.Join(ret, autoClipboard(ctx, d, r))
	} else {
		r.Clipboard = "unsupported or permission unavailable"
	}
	if !caps.Input {
		r.Input = "unsupported or Accessibility/input permission unavailable"
		return ret
	}
	ret = errors.Join(ret, autoInput(ctx, in, d, r))
	return ret
}

// Native cursor is tested in a separate stream after the primary desktop
// closes on Mac/Windows. Windows candidate is GDI, never misreported as DXGI.
// Only use the explicitly selected display.
func separateCursorCheck(ctx context.Context, s desktop.Spec) string {
	label := "separate native cursor"
	if runtime.GOOS == "windows" {
		label = "separate GDI cursor"
	}
	p, e := platform(false, false, false, true)
	if e != nil {
		return "unsupported " + label
	}
	c, e := p.Capabilities(ctx)
	if e != nil || !c.Cursor {
		return "unsupported " + label
	}
	d, e := p.Open(ctx, s)
	if e != nil {
		return "FAIL " + label + ": " + e.Error()
	}
	defer d.Close()
	v := autoCursor(ctx, d)
	if v.Shape == nil {
		return "not confirmed " + label + " (no visible cursor)"
	}
	return "PASS " + label + " shape (position movement not tested)"
}

// gpuErrorProbe keeps only a short diagnostic prefix in memory and converts
// known runtime failure signatures to a safe category. No user paths, text,
// clipboard content, arbitrary child output, or screenshots enter the report.
type gpuErrorProbe struct{ prefix []byte }

func (g *gpuErrorProbe) Write(b []byte) (int, error) {
	if len(g.prefix) < 8192 {
		g.prefix = append(g.prefix, b[:min(len(b), 8192-len(g.prefix))]...)
	}
	return len(b), nil
}
func (g *gpuErrorProbe) kind() string {
	s := string(g.prefix)
	switch {
	case strings.Contains(s, "panic: runtime error: invalid memory address"):
		return "native runtime nil-pointer panic"
	case strings.Contains(s, "fatal error: unexpected signal"):
		return "native runtime signal"
	case strings.Contains(s, "fatal error: checkptr"):
		return "native pointer verification failure"
	case strings.Contains(s, "panic:"):
		return "Go panic"
	case strings.Contains(s, "fatal error:"):
		return "Go fatal runtime error"
	default:
		return ""
	}
}
func gpuFailureSummary(result, detail, stage string, err error, kind string) string {
	out := "FAIL: " + err.Error()
	if kind == "" && (strings.Contains(detail, "no usable DRM render node") || strings.Contains(detail, "unsupported by vaapi") && strings.Contains(detail, "no usable DRM")) {
		out = "UNAVAILABLE: no usable DRM GPU"
	}
	if stage != "" && stage != "complete" {
		out += "; interrupted at " + stage
	}
	if kind != "" {
		out += "; " + kind
	}
	if detail != "" {
		out += "; " + detail
	}
	if result != "" && result != "not verified" {
		out += "; prior stage: " + result
	}
	return out
}

func displayCheckStatus(s string) string {
	if len([]rune(s)) > 88 {
		return string([]rune(s)[:85]) + "..."
	}
	return s
}
