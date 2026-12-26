// Package cli runs the go-desktop host CLI on application-provided streams.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/h264/hwcodec"
	"github.com/VaalaCat/go-desktop/codec/video"
	videohw "github.com/VaalaCat/go-desktop/codec/video/hwcodec"
	corecli "github.com/VaalaCat/go-desktop/internal/cli"
	"github.com/VaalaCat/go-desktop/internal/cliconfig"
	rdpcli "github.com/VaalaCat/go-desktop/protocol/rdp/cli"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ErrSessionInterrupted 表示原生 stdio 在开始采集后失败。
var ErrSessionInterrupted = corecli.ErrSessionInterrupted

// DispatchError 表示命令分派错误，退出码为 2。
type DispatchError struct{ error }

// Run 将一条命令分派到桌面服务或独立工具。Stdio 服务结束时关闭传入的输入输出流。
func Run(ctx context.Context, args []string, stdin io.ReadCloser, stdout io.WriteCloser, stderr io.Writer) error {
	// 1. 创建命令树，注册统一的桌面服务。
	root := &cobra.Command{
		Use: "go-desktop", Short: "Share and capture a desktop over Web, VNC, or RDP.",
		SilenceUsage: true, SilenceErrors: true,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return DispatchError{err}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetArgs(append([]string{}, args...))
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		var invalid *pflag.InvalidValueError
		if errors.As(err, &invalid) {
			err = fmt.Errorf("invalid value for --%s", invalid.GetFlag().Name)
		}
		return DispatchError{err}
	})
	root.AddCommand(newServeCommand())

	// 2. 注册原有工具，直接传递其参数和调用方的流。
	video := corecli.VideoFactories{
		Provider: func(node string) video.Provider { return videohw.Provider{RenderNode: node} },
		Encoder: func(fps float64, bitrate int) h264.EncoderFactory {
			return hwcodec.EncoderFactory(hwcodec.Options{FPS: fps, Bitrate: bitrate})
		},
		SurfaceEncoder: func(fps float64, bitrate int) h264.SurfaceEncoderFactory {
			return hwcodec.SurfaceEncoderFactory(hwcodec.Options{FPS: fps, Bitrate: bitrate})
		},
		SurfaceRegionEncoder: func(fps float64, bitrate int) h264.SurfaceRegionEncoderFactory {
			return hwcodec.SurfaceRegionEncoderFactory(hwcodec.Options{FPS: fps, Bitrate: bitrate})
		},
		Decoder: hwcodec.DecoderFactory,
	}
	for _, tool := range []struct {
		name, short, long string
		protocol          bool
	}{
		{"serve-stdio", "Serve a synthetic desktop over stdio", "Send synthetic desktop frames over a caller-owned VNC or Native Session stream.", true},
		{"native-stdio", "Serve the local desktop over stdio", "Share a local display over a caller-owned VNC or Native Session stream.", true},
		{"capture", "Capture a frame from a remote desktop", "Connect to a VNC endpoint or a Native Session stream and save a frame.", true},
		{"capture-stdio", "Capture a frame from a child process", "Read a display frame over stdio from a command supplied after --.", true},
		{"displays", "List local displays", "Report available displays and native capture capabilities as JSON.", false},
		{"video-capabilities", "List video codec capabilities", "Report available encoders and decoders for Native Session video.", false},
		{"video-check", "Check a video codec", "Probe a video encoder or decoder for use with Native Session.", false},
		{"rdp-cert", "Generate a persistent RDP TLS certificate", "Generate a self-signed 30-day certificate and a private key without overwriting existing files.", false},
	} {
		root.AddCommand(&cobra.Command{
			Use: tool.name, Short: tool.short,
			Long:               tool.long + "\nUse -h for options. Supports --config FILE (JSON) and GO_DESKTOP_* environment variables.",
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				if tool.name == "rdp-cert" {
					return rdpcli.Run(cmd.Context(), append([]string{"cert"}, args...), stdout, stderr)
				}
				if tool.protocol {
					protocol, err := cliconfig.Protocol(args)
					if err != nil {
						return DispatchError{err}
					}
					if protocol == "rdp" {
						return DispatchError{errors.New("RDP is available through serve; use a standard RDP viewer or the Go RDP client SDK")}
					}
				}
				return corecli.Run(cmd.Context(), append([]string{tool.name}, args...), stdin, stdout, stderr, video)
			},
		})
	}
	return root.ExecuteContext(ctx)
}
