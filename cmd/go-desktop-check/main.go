// go-desktop-check is a local, opt-in diagnostic; no socket listener or upload.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
)

type listing struct {
	Caps              desktop.Capabilities `json:"capabilities"`
	Displays          []desktop.Display    `json:"displays"`
	SelectionRequired bool                 `json:"selection_required,omitempty"`
	DisplaySelection  string               `json:"display_selection,omitempty"`
}
type report struct {
	Version               string `json:"version"`
	OS                    string `json:"os"`
	Arch                  string `json:"arch"`
	OSVersion             string `json:"os_version,omitempty"`
	Mode                  string `json:"mode"`
	Backend               string `json:"backend,omitempty"`
	DisplayID             string `json:"selected_display_id,omitempty"`
	Before, Active, After listing
	ActiveEnumeration     string                        `json:"active_enumeration,omitempty"`
	SourceSamples         []sourceSample                `json:"source_samples,omitempty"`
	CloseStats            *desktop.CaptureCallbackStats `json:"close_stats,omitempty"`
	Captures              []captureInfo                 `json:"captures"`
	Changed               bool                          `json:"changed"`
	Input                 string                        `json:"input"`
	NativeInput           string                        `json:"native_input"`
	Digitizer             string                        `json:"digitizer,omitempty"`
	Clipboard             string                        `json:"clipboard"`
	Cursor                string                        `json:"cursor"`
	Lifecycle             string                        `json:"lifecycle"`
	Result                string                        `json:"result"`
	Error                 string                        `json:"error,omitempty"`
	Automatic             *autoReport                   `json:"automatic,omitempty"`
}
type captureInfo struct {
	File          string `json:"file"`
	Width, Height int
	SHA256        string `json:"pixel_sha256"`
}

func main() {
	if len(os.Args) == 4 && os.Args[1] == "--owned-app-fixture" {
		if err := ownedAppFixture(os.Args[2], os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if len(os.Args) == 2 && os.Args[1] == "--list" {
		if err := listOnly(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	fs := flag.NewFlagSet("go-desktop-check", flag.ExitOnError)
	clip := fs.Bool("clipboard", false, "opt-in manual clipboard test (overwrites only the explicit test value)")
	auto := fs.Bool("auto", false, "one-pass visible terminal test and local report archive")
	gpuOnly := fs.Bool("gpu-only", false, "synthetic GPU and multi-codec diagnostics only: no desktop capture, input, or clipboard")
	saveScreen := fs.Bool("save-screen", false, "with --auto, explicitly save two complete desktop PNGs locally (excluded from report ZIP)")
	extended := fs.Bool("extended", false, "compatibility alias: full automatic mode")
	readOnly := fs.Bool("read-only", false, "with --auto only capture and passive diagnostics")
	metadataOnly := fs.Bool("metadata-only", false, "skip protocol/frame changes; test explicitly selected cursor or clipboard independently")
	cursor := fs.Bool("cursor", false, "opt-in cursor shape/position test")
	fs.Parse(os.Args[1:])
	if *gpuOnly && (*extended || *readOnly || *saveScreen || *clip || *cursor || *metadataOnly) {
		fmt.Fprintln(os.Stderr, "--gpu-only cannot be combined with desktop/clipboard/input tests")
		os.Exit(2)
	}
	if (*extended || *readOnly || *saveScreen) && !*auto {
		fmt.Fprintln(os.Stderr, "--extended, --read-only and --save-screen require --auto")
		os.Exit(2)
	}
	if *auto && (*metadataOnly || *clip || *cursor) {
		fmt.Fprintln(os.Stderr, "--auto asks for explicit complete fixture-test consent; --read-only limits it to passive checks")
		os.Exit(2)
	}
	if *metadataOnly && !*clip && !*cursor {
		fmt.Fprintln(os.Stderr, "--metadata-only requires --cursor and/or --clipboard")
		os.Exit(2)
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "Unexpected arguments")
		os.Exit(2)
	}
	out, err := os.MkdirTemp(".", "go-desktop-report-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	r := report{Version: "go-desktop-check-11", OS: runtime.GOOS, Arch: runtime.GOARCH, OSVersion: osVersion(), Result: "incomplete", Input: "not tested", NativeInput: "not tested", Lifecycle: "not tested"}
	if *gpuOnly {
		runGPUOnly(ctx, out, &r, runGPUChild, runMultiCodecChild)
		err = ctx.Err()
	} else if *auto {
		err = runAuto(ctx, bufio.NewReader(os.Stdin), out, &r, !*readOnly, *saveScreen)
	} else {
		err = run(ctx, bufio.NewReader(os.Stdin), out, &r, *clip, *cursor, *metadataOnly)
	}
	if err != nil {
		r.Error = err.Error()
		r.Result = "failed or incomplete"
		fmt.Println("验收未通过或未完成:", err)
	}
	b, e := json.MarshalIndent(r, "", "  ")
	if e == nil {
		e = os.WriteFile(filepath.Join(out, "report.json"), b, 0600)
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, "无法写报告:", e)
		os.Exit(1)
	}
	if *auto || *gpuOnly {
		if archive, zipErr := archiveReports(out); zipErr != nil {
			fmt.Println("报告打包失败:", zipErr)
			err = errors.Join(err, zipErr)
		} else {
			fmt.Printf("\n统一报告：%s\n仅需回传这一个 ZIP；不包含桌面截图或剪贴板内容。没有上传任何内容。\n", archive)
		}
	} else {
		fmt.Printf("\n报告目录: %s\n没有上传任何内容。请检查截图，仅回传你愿意分享的 report.json / PNG。\n", out)
	}
	if err != nil {
		os.Exit(1)
	}
}
func listOnly(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, e := platform(false, true, false, false)
	if e != nil {
		return e
	}
	l, e := readListing(ctx, p)
	if e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(l)
}
func readListing(ctx context.Context, p desktop.Provider) (listing, error) {
	c, e := p.Capabilities(ctx)
	if e != nil {
		return listing{}, e
	}
	l := listing{Caps: c}
	if c.Capture {
		l.Displays, e = p.ListDisplays(ctx)
		if errors.Is(e, desktop.ErrDisplaySelectionRequired) {
			l.SelectionRequired = true
			l.DisplaySelection = "compositor-consent"
			l.Displays = nil
			return l, nil
		}
		if e != nil {
			return listing{}, e
		}
	}
	return l, nil
}

// Use a separate process, so enumerating the pre-test monitors does not prime
// CGVirtualDisplay's mode cache in the process that creates the new display.
func list(ctx context.Context) (listing, error) {
	var l listing
	exe, e := os.Executable()
	if e != nil {
		return l, e
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, e := exec.CommandContext(ctx, exe, "--list").Output()
	if e != nil {
		var x *exec.ExitError
		if errors.As(e, &x) {
			return l, fmt.Errorf("display enumeration: %s", strings.TrimSpace(string(x.Stderr)))
		}
		return l, e
	}
	e = json.Unmarshal(b, &l)
	return l, e
}

// Do not launch a second copy of this macOS executable while SCStream is
// running. P8 real CPU capture stopped after two callbacks whereas the
// isolated GPU subprocess succeeded; same-binary mid-stream enumeration is
// one confounder. Existing-display Open already validates the exact ID.
// Virtual creation still needs an in-process enumeration to identify the new
// screen; the preflight and post-close listings remain separate processes.
func activeListing(ctx context.Context, p desktop.Provider, s desktop.Spec, before listing) (listing, string, error) {
	return activeListingForOS(ctx, p, s, before, runtime.GOOS)
}
func activeListingForOS(ctx context.Context, p desktop.Provider, s desktop.Spec, before listing, osName string) (listing, string, error) {
	if before.SelectionRequired {
		return before, "compositor consent; no pre-grant or post-grant monitor IDs exposed", nil
	}
	if osName == "darwin" && !s.Virtual {
		return before, "preflight selection; intentionally no live SCShareableContent/subprocess query", nil
	}
	c, e := p.Capabilities(ctx)
	if e != nil {
		return listing{}, "in-process", e
	}
	ds, e := p.ListDisplays(ctx)
	return listing{Caps: c, Displays: ds}, "in-process provider enumeration", e
}
func prompt(ctx context.Context, in *bufio.Reader, msg string) (string, error) {
	fmt.Print(msg)
	type reply struct {
		s string
		e error
	}
	ch := make(chan reply, 1)
	go func() { s, e := in.ReadString('\n'); ch <- reply{strings.TrimSpace(s), e} }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case v := <-ch:
		return v.s, v.e
	}
}
func ask(ctx context.Context, in *bufio.Reader, msg string) (bool, error) {
	s, e := prompt(ctx, in, msg+" [y/N] ")
	return strings.EqualFold(s, "y") || strings.EqualFold(s, "yes"), e
}
func run(ctx context.Context, in *bufio.Reader, out string, r *report, clip, cursor, metadataOnly bool) (ret error) {
	r.NativeInput = "not tested"
	r.Clipboard = "disabled"
	r.Cursor = "not tested"
	fmt.Println("go-desktop · 真机自测（不联网、不安装驱动、不上传）")
	if runtime.GOOS == "windows" && cursor {
		fmt.Println("独立光标将使用 DXGI 原生 pointer metadata（与画面帧独立），不回退 GDI。")
	}
	fmt.Println("请只测试空白文本编辑器/记事本窗口；测试会采集所选显示器的完整画面。")
	r.Before, ret = list(ctx)
	if ret != nil {
		return ret
	}
	if r.Before.SelectionRequired {
		return errors.New("Wayland Portal 需在系统授权窗口选择屏幕；请用 --auto（只读用 --auto --read-only），本模式不会自动请求授权")
	}
	if !r.Before.Caps.Capture {
		switch runtime.GOOS {
		case "darwin":
			return errors.New("屏幕录制权限缺失或无 GUI 会话。请在系统设置 > 隐私与安全性 > 屏幕与系统音频录制中授权终端/本测试程序，退出并重试。")
		case "windows":
			return errors.New("DXGI 屏幕采集不可用；请在交互式桌面测试（不要在 Session 0 / UAC 安全桌面），本测试不回退 GDI")
		default:
			return errors.New("X11 捕获不可用；请在已授权的 X11 图形会话中运行，Wayland 需支持相应 compositor 协议")
		}
	}
	fmt.Println("1. 实体/已有显示器")
	if supportsVirtual() {
		fmt.Println("2. 创建 1280×720 虚拟扩展屏 (macOS 私有 API)")
	} else if runtime.GOOS == "windows" {
		fmt.Println("可选择已外部配置的真实虚拟显示器；本包不会安装驱动。")
	} else {
		fmt.Println("已有 X11 root、独立 Xvfb 或受支持的 Wayland 输出；不是自动创建的虚拟扩展屏。")
	}
	choice, e := prompt(ctx, in, "选择: ")
	if e != nil {
		return e
	}
	s := desktop.Spec{}
	switch choice {
	case "1":
		r.Mode = "existing display"
		for i, d := range r.Before.Displays {
			fmt.Printf("%d. %s · %dx%d\n", i+1, d.Name, d.PixelSize.X, d.PixelSize.Y)
		}
		raw, e := prompt(ctx, in, "屏幕序号: ")
		if e != nil {
			return e
		}
		var i int
		if _, e = fmt.Sscan(raw, &i); e != nil || i < 1 || i > len(r.Before.Displays) {
			return errors.New("invalid display selection")
		}
		s.DisplayID = r.Before.Displays[i-1].ID
		r.DisplayID = s.DisplayID
	case "2":
		if !supportsVirtual() {
			return errors.New("virtual create unavailable")
		}
		r.Mode = "virtual extended display"
		s.Virtual = true
		s.Size = image.Pt(1280, 720)
		fmt.Println("新屏幕不是独立会话；可能留下固定显示器的 ICC 配置。不修改其分辨率。")
	default:
		return errors.New("invalid choice")
	}
	input := false
	if !metadataOnly {
		input, e = ask(ctx, in, "是否启用可选的键鼠测试（全局输入，需系统相应权限）？")
		if e != nil {
			return e
		}
	}
	if clip {
		fmt.Println("剪贴板测试将读取并覆盖系统剪贴板；不会保存其原始内容。请先复制测试文字 go-desktop clipboard A 中文（勿复制任何隐私内容）。")
		var consent bool
		consent, e = ask(ctx, in, "已复制指定测试文字，允许此次剪贴板读写？")
		if e != nil {
			return e
		}
		clip = consent
	}
	p, e := platform(input, s.Virtual, clip, cursor)
	if e != nil {
		return e
	}
	c, e := p.Capabilities(ctx)
	if e != nil {
		return e
	}
	if input && !c.Input {
		fmt.Println("输入权限不可用，本次仅测试画面。可授权后重试。")
		input = false
		p, e = platform(false, s.Virtual, clip, cursor)
		if e != nil {
			return e
		}
	}
	if s.Virtual && !c.VirtualDisplay {
		return errors.New("private CGVirtualDisplay unavailable")
	}
	ok, e := ask(ctx, in, "请先关闭私人窗口、通知，并确认可以开始采集所选屏幕。开始？")
	if e != nil {
		return e
	}
	if !ok {
		return errors.New("cancelled before capture")
	}
	d, e := p.Open(ctx, s)
	if e != nil {
		return e
	}
	r.Backend = runtime.GOOS
	if x, ok := d.(interface{ Backend() string }); ok {
		r.Backend = x.Backend()
	} else if runtime.GOOS == "darwin" {
		r.Backend = "ScreenCaptureKit"
	} else if runtime.GOOS == "linux" {
		r.Backend = "X11/GetImage"
	}
	defer func() {
		closeErr := d.Close()
		r.CloseStats = callbackStats(d)
		ret = errors.Join(ret, closeErr)
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r.After, e = list(cctx)
		ret = errors.Join(ret, e)
		if s.Virtual && r.DisplayID != "" && e == nil && closeErr == nil {
			if contains(r.After, r.DisplayID) {
				r.Lifecycle = "FAIL: virtual display still listed"
				ret = errors.Join(ret, errors.New(r.Lifecycle))
			} else {
				r.Lifecycle = "PASS: virtual display appeared and disappeared"
			}
		}
	}()
	r.Active, r.ActiveEnumeration, e = activeListing(ctx, p, s, r.Before)
	if e != nil {
		return e
	}
	if s.Virtual {
		var newIDs []string
		for _, d := range r.Active.Displays {
			if !contains(r.Before, d.ID) {
				newIDs = append(newIDs, d.ID)
			}
		}
		if len(newIDs) != 1 {
			return fmt.Errorf("expected exactly one new display, got %d", len(newIDs))
		}
		r.DisplayID = newIDs[0]
		fmt.Printf("虚拟屏已出现：ID %s。请在系统显示器设置中验证，然后把空白测试窗口拖进去。\n", r.DisplayID)
	}
	if !contains(r.Active, r.DisplayID) {
		return errors.New("selected display not enumerated")
	}
	if s.Virtual {
		ok, e = ask(ctx, in, "系统中确实出现独立扩展屏、不是镜像？")
		if e != nil {
			return e
		}
		if !ok {
			return errors.New("user did not confirm extended display")
		}
	}
	// Keep independent native metadata validation decoupled from RFB and
	// visible pixel changes. Explicit opt-in only; never inspect old clipboard.
	runMetadata := func() error {
		var errs error
		if cursor {
			errs = errors.Join(errs, checkCursor(ctx, in, d, out, r))
		}
		if clip {
			errs = errors.Join(errs, checkClipboard(ctx, in, d, r))
		}
		return errs
	}
	if metadataOnly {
		if e := runMetadata(); e != nil {
			return e
		}
		r.Result = "metadata-only; inspect cursor and clipboard fields (pixel streaming not tested)"
		return nil
	}
	conn, peer := net.Pipe()
	session, stop := context.WithCancel(ctx)
	defer stop()
	server := rfb.NewServer(d, rfb.ServerConfig{AllowNone: true, ReadOnly: !input, MaxViewers: 1})
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(session, peer) }()
	defer func() {
		stop()
		conn.Close()
		peer.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			ret = errors.Join(ret, errors.New("RFB server shutdown timed out"))
		}
	}()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	client, e := rfb.Connect(session, conn, rfb.ClientConfig{AllowNone: true})
	if e != nil {
		return e
	}
	defer client.Close()
	conn.SetDeadline(time.Time{})
	fmt.Println("使用空白文本编辑器测试窗口，输入文字 go-desktop Test A。请保证所选屏幕没有隐私内容。")
	if _, e = prompt(ctx, in, "准备好后回车，保存第 1 张截图: "); e != nil {
		return e
	}
	time.Sleep(500 * time.Millisecond)
	if e = recordSource(ctx, d, r, "before frame-1"); e != nil {
		return e
	}
	x, e := capture(conn, client, out, "frame-1.png")
	if e != nil {
		return e
	}
	r.Captures = append(r.Captures, x)
	fmt.Println("更改测试文字或窗口颜色/位置，例如 go-desktop Test B。")
	if _, e = prompt(ctx, in, "准备好后回车，保存第 2 张截图: "); e != nil {
		return e
	}
	time.Sleep(500 * time.Millisecond)
	if len(r.SourceSamples) > 0 {
		prev := r.SourceSamples[0].Sequence
		wait, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, _, freshErr := desktop.WaitNextPixels(wait, d, prev)
		cancel()
		if freshErr != nil {
			fmt.Println("未收到新的采集源帧；本次第二张 PNG 仅用于诊断，可能是缓存旧帧。")
		}
	}
	if e = recordSource(ctx, d, r, "before frame-2"); e != nil {
		return e
	}
	x, e = capture(conn, client, out, "frame-2.png")
	if e != nil {
		return e
	}
	r.Captures = append(r.Captures, x)
	r.Changed = r.Captures[0].SHA256 != x.SHA256
	if !r.Changed {
		// Prove whether the backend advances after the first new test prompt.
		// Keep the original user-evidence screenshots and add source diagnostics.
		if e := recordSource(ctx, d, r, "after identical wire frames"); e != nil {
			return e
		}
		pctx, pcancel := context.WithTimeout(ctx, 4*time.Second)
		defer pcancel()
		baseline := r.SourceSamples[len(r.SourceSamples)-1].Sequence
		for {
			f, ch, err := desktop.ReadPixels(pctx, d)
			if err != nil {
				break
			}
			if f.Sequence > baseline {
				break
			}
			select {
			case <-pctx.Done():
			case <-ch:
			}
			if pctx.Err() != nil {
				break
			}
		}
		_ = recordSource(ctx, d, r, "after update wait")
		return errors.Join(errors.New("two RFB screenshots are identical; inspect source_samples and native frame counters to distinguish capture stall from unchanged content"), runMetadata())
	}
	if s.Virtual && (x.Width != 1280 || x.Height != 720) {
		return errors.New("unexpected virtual framebuffer dimensions")
	}
	if input {
		ok, e = ask(ctx, in, "要测试远端输入吗？接下来有 5 秒切换焦点到空白文本编辑器，之后鼠标会移动到屏幕中央并注入字符 v（无点击/快捷键）")
		if e != nil {
			return e
		}
		if ok {
			fmt.Println("请现在切换焦点到空白测试文档！")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(5 * time.Second):
			}
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			for _, ev := range []desktop.Event{{Kind: desktop.Pointer, Position: image.Pt(x.Width/2, x.Height/2)}, {Kind: desktop.Key, Keysym: 'v', Down: true}, {Kind: desktop.Key, Keysym: 'v', Down: false}} {
				if e = client.SendInput(ev); e != nil {
					return e
				}
			}
			conn.SetDeadline(time.Time{})
			time.Sleep(time.Second)
			fmt.Println("输入完成。请回终端，确认鼠标移动和文档出现 v。")
			ok, e = ask(ctx, in, "确认鼠标和字符均正确？")
			if e != nil {
				return e
			}
			if ok {
				r.Input = "PASS (user observed)"
			} else {
				r.Input = "FAIL (user observed)"
			}
		}
	}
	if input && c.PhysicalKeys && c.TextInput {
		physical, pok := d.(desktop.PhysicalKeySink)
		text, tok := d.(desktop.TextSink)
		if pok && tok {
			ok, e := ask(ctx, in, "附加测试 SDK 原生物理按键与 UTF-8 中文？请在 5 秒内焦点切换至空白文档。程序会按下/释放物理 A 键（美式布局为 a），并直接输入 ABC 和（如支持）‘ 中文测试’，不使用剪贴板。是否开始？")
			if e != nil {
				return e
			}
			if ok {
				fmt.Println("请切换至空白测试文档！")
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(5 * time.Second):
				}
				if e = physical.KeyPhysical(ctx, desktop.KeyUsageA, true); e != nil {
					r.NativeInput = "FAIL physical"
					return e
				}
				if e = physical.KeyPhysical(ctx, desktop.KeyUsageA, false); e != nil {
					r.NativeInput = "FAIL physical release"
					return e
				}
				chinese, textErr := checkNativeText(ctx, text)
				if textErr != nil {
					r.NativeInput = "FAIL text"
					return textErr
				}
				time.Sleep(time.Second)
				ok, e = ask(ctx, in, "确认物理键、ABC（若显示）和（如支持）中文文字均正确（请回到终端）？")
				if e != nil {
					return e
				}
				if ok {
					if chinese {
						r.NativeInput = "PASS physical and Unicode (user observed)"
					} else {
						r.NativeInput = "PASS physical and mapped ASCII; Chinese unsupported by current Linux keymap"
					}
				} else {
					r.NativeInput = "FAIL (user observed)"
				}
			}
		}
	} else if input {
		r.NativeInput = "unsupported by current provider"
	}

	if e = runMetadata(); e != nil {
		return e
	}
	r.Result = "capture changed; inspect PNGs to confirm content"
	if r.Input == "FAIL (user observed)" || r.NativeInput == "FAIL (user observed)" {
		return errors.New("input was not observed")
	}
	return nil
}
func contains(l listing, id string) bool {
	for _, d := range l.Displays {
		if d.ID == id {
			return true
		}
	}
	return false
}
func capture(conn net.Conn, c *rfb.Client, out, name string) (captureInfo, error) {
	conn.SetDeadline(time.Now().Add(12 * time.Second))
	defer conn.SetDeadline(time.Time{})
	info := c.Info()
	if e := c.Request(image.Rect(0, 0, info.Width, info.Height), false); e != nil {
		return captureInfo{}, e
	}
	u, e := c.ReadUpdate()
	if e != nil {
		return captureInfo{}, e
	}
	if u.Resized {
		return captureInfo{}, errors.New("display resized during test")
	}
	return writePNG(out, name, u.Buffer)
}
func writePNG(out, name string, b *frame.Buffer) (captureInfo, error) {
	if e := b.Validate(0); e != nil {
		return captureInfo{}, e
	}
	im := image.NewNRGBA(b.Bounds())
	for y := 0; y < b.Height; y++ {
		row := b.Row(y, 0, b.Width)
		for x := 0; x < b.Width; x++ {
			i := x * 4
			j := y*im.Stride + i
			im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = row[i+2], row[i+1], row[i], 255
		}
	}
	f, e := os.OpenFile(filepath.Join(out, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return captureInfo{}, e
	}
	e = errors.Join(png.Encode(f, im), f.Close())
	return captureInfo{File: name, Width: b.Width, Height: b.Height, SHA256: fmt.Sprintf("%x", sha256.Sum256(im.Pix))}, e
}
