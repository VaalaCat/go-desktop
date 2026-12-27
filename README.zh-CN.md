<div align="center">
  <img src="assets/brand/logo.png" width="210" alt="go-desktop 的 Gopher 吉祥物">
  <h1>go-desktop</h1>
  <p>
    <a href="LICENSE"><img alt="MIT 许可证" src="https://img.shields.io/badge/license-MIT-blue"></a>
    <img alt="CGO_ENABLED=0" src="https://img.shields.io/badge/CGO__ENABLED-0-00ADD8">
    <img alt="Go 1.27.1 或更高版本" src="https://img.shields.io/badge/Go-1.27.1%2B-00ADD8">
  </p>
  <p><strong>纯 Go、高性能、易嵌入的跨平台远程桌面与 Computer Use 引擎。</strong></p>
  <p>无需 CGO 直连原生屏幕与受支持后端上的单个窗口；一套共享采集会话，同时驱动本地 Go 应用、VNC、RDP、Native Session、浏览器 WASM 与 WASI/Rust 跨语言宿主。</p>
  <p><a href="README.md">English</a></p>
</div>

```text
原生桌面 / 窗口（CGO_ENABLED=0）                可选加速与语义能力
macOS ScreenCaptureKit · Windows DXGI/GDI      GPU Surface（IOSurface / DMA-BUF）
Linux X11 · Wayland（Direct & Portal）         硬件编解码（VideoToolbox / MF / VA-API）
                                               无障碍树（AX / AT-SPI / UIA）
                       │
                       ▼
         共享采集与控制引擎（godesktop）
         一次采集 · 多视口独立缩放 · 按需控权 · 窗口级路由
                       │
      ┌────────────────┼────────────────┬────────────────────┐
      ▼                ▼                ▼                    ▼
   Go SDK          VNC / RFB &     Native Session      跨语言复用
 本地应用与        可选 RDP        混合视频 + 静止      浏览器 JS/WASM
 自动化控制      （含 RemoteApp）   无损恢复 + 独立      WASI / Rust 宿主
                                    JPEG 预览
```

## 为什么选 go-desktop

- **纯 Go（`CGO_ENABLED=0`）直通原生后端：** 标准 Go 工具链直接构建 macOS（ScreenCaptureKit）、Windows（DXGI / GDI）、Linux X11 与 Linux Wayland（Direct / Portal 自动选择）原生能力，无需配 C 编译器、Objective-C 工具链或平台编译标签。
- **为高性能与弱网体验设计：** 单次原生采集、多查看器共享，每个查看器可按独立尺寸输出（`AttachViewport` / `AttachScaledViewport`）且不改动物理显示器分辨率；自有 Native Session 协议可协商控制与画面分通道传输，动态时走视频或独立 JPEG 预览、静止时自动恢复无损精确像素，支持帧额度自适应以及可选硬件编解码（VideoToolbox / Media Foundation / VA-API）和原生 GPU surface。
- **易用、极易嵌入：** Go SDK 默认只采集、按需开启输入（`godesktop.Open`），不绑死端口和传输层——把同一个活跃会话直接接进你自己的 WebSocket、SSH、stdio 或任意 `io.ReadWriteCloser`，身份认证、权限与路由完全由宿主应用掌控。
- **一套引擎，多协议直连：** 同一采集源服务 VNC/RFB 与 RDP 客户端（可选 Classic RemoteApp）。CLI 内置零依赖 [`<go-desktop-viewer>`](web/README.md)，浏览器默认走 Native Session，由本地打包的 Worker 解码。
- **窗口级定向共享 & AI Computer Use 就绪：** 在受支持的后端上按原生窗口采集、按应用分组授权，不必把整块屏幕交出去；结合可选的跨平台无障碍模块（macOS AX / Linux AT-SPI / Windows UIA），同时提供画面、控件树与语义动作。
- **跨语言协议复用：** 将 Go 协议引擎编译为浏览器 JS/WASM 或 WASI（`cmd/go-desktop-wasi`），并附带现成的 Rust/Wasmtime 宿主绑定（`bindings/rust`），其他语言可直接复用 RFB 与 Native Session 而不必重写协议栈。

## 快速开始

```sh
go get github.com/VaalaCat/go-desktop
```

### 1. 打开共享采集会话、挂独立缩放视口、按需输入

```go
ctx := context.Background()

// 默认只采集画面；显式传入 WithInput() 开启键鼠控制。
sess, err := godesktop.Open(ctx, godesktop.WithInput())
if err != nil {
	log.Fatal(err)
}
defer sess.Close()

// 挂载一个独立只读视口，缩放到 1280x720 输出，不改动物理显示器分辨率。
preview, err := sess.AttachViewport(false, image.Pt(1280, 720))
if err != nil {
	log.Fatal(err)
}
defer preview.Close()

// 从缩放视口读取一帧画面。
scaled, _, err := preview.Snapshot(ctx)
if err != nil {
	log.Fatal(err)
}
_ = scaled

// 授权后执行键鼠操作。
if err := sess.Click(ctx, 420, 300); err != nil {
	log.Fatal(err)
}
if err := sess.TypeText(ctx, "hello from go-desktop"); err != nil {
	log.Fatal(err)
}
```

只需要一次截图？直接调 `godesktop.Screenshot(ctx)`（完整可运行示例见 [examples/screenshot](examples/screenshot/)）。

### 2. 几行代码把桌面嵌入你自己的连接

```go
// 把同一个活跃采集会话挂到任意已认证的 io.ReadWriteCloser（WebSocket / SSH / stdio 等）。
view, err := sess.Attach(false) // 只读视图；远程控制还需在协议服务端显式开启
if err != nil {
	return err
}
defer view.Close()

// 在已认证的可信流上提供只读 Native Session（默认精确帧；配置 Hybrid 与编码器后可开启混合视频）：
srv := session.NewServer(view, session.ServerConfig{TrustedStream: true})
return srv.ServeConn(ctx, conn)

// 或者用同一个 view 直接换成标准 VNC（RFB）：
// rfb.NewServer(view, rfb.ServerConfig{VNCPassword: pass, ReadOnly: true}).ServeConn(ctx, conn)
```

### 3. 用单个二进制共享桌面

从 [GitHub Releases](https://github.com/VaalaCat/go-desktop/releases) 下载对应平台的二进制，或在仓库根目录运行 `bash scripts/build-release.sh`（Go 1.27.4+，产物在 `dist/release/`）。

```sh
go-desktop serve             # 共享本机桌面
go-desktop serve --synthetic # 或体验无需桌面权限的交互式合成桌面
```

两条命令默认同时启动 Native Session Web `:6080`、VNC `:5900` 和 RDP `:3389`。在本机打开 <http://127.0.0.1:6080>。默认监听所有 IPv4 接口且不设密码；可用 `--password` 开启认证、用 `--view-only` 禁用远程输入和剪贴板。回环绑定和安全远程访问见 [CLI 快速入门](docs/guides/quickstart.md)。

## 平台支持与权限

| 平台 | 原生技术栈 | 所需权限与条件 |
|---|---|---|
| macOS | ScreenCaptureKit、VideoToolbox、AX | 屏幕录制权限（采集）；辅助功能权限（输入） |
| Windows | DXGI Desktop Duplication / GDI、Media Foundation、UIA | 交互式 Windows 会话，不绕过安全桌面保护 |
| Linux X11 | XGB / MIT-SHM / XComposite、VA-API、AT-SPI | 已授权的 X 会话（`DISPLAY`）；XTEST（输入） |
| Linux Wayland | Direct（screencopy / DMA-BUF）与 Portal（PipeWire）、VA-API、AT-SPI | 合成器允许 Direct 权限，或通过系统 Portal 弹窗授权 |

各后端详细支持见[能力矩阵](docs/capabilities.md)与[平台配置](docs/guides/getting-started.md#platform-setup)。`CGO_ENABLED=0` 免除的是 C 编译工具链，不免除系统权限、运行时库或驱动要求。

## 文档与生态

- **上手：** [文档索引](docs/README.md) · [Go SDK 指南](docs/guides/getting-started.md) · [CLI 快速入门](docs/guides/quickstart.md)
- **嵌入与路由：** [嵌入指南](docs/guides/embedding.md) · [长期多查看器会话](docs/guides/persistent-embedding.md) · [窗口与应用目标共享](docs/guides/target-sessions.md)
- **协议与跨语言：** [协议选择](docs/guides/protocols.md) · [Native Session 线协议参考](docs/reference/session.md) · [RDP 模块](protocol/rdp/README.md) · [浏览器 WASM](web/README.md) · [Rust / WASI 宿主](bindings/rust/README.md)
- **项目与安全：** [安全与漏洞报告](SECURITY.md) · [贡献指南](CONTRIBUTING.md) · [行为准则](CODE_OF_CONDUCT.md) · [变更记录](CHANGELOG.md)

## 许可证

原创代码采用 [MIT 许可证](LICENSE)。参见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) 与 [assets/brand/README.md](assets/brand/README.md)。
