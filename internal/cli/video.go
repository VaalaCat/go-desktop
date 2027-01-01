package cli

import (
	"context"
	"flag"
	"fmt"
	"github.com/VaalaCat/go-desktop/codec/h264"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/protocol/rfb"
	"github.com/VaalaCat/go-desktop/protocol/session"
	"log"
	"math"
	"time"
)

// VideoFactories are injected by the optional hardware binary. The base
// CLI and core module do not import any codec runtime or hardware loader.
type VideoFactories struct {
	Provider             func(renderNode string) video.Provider
	Encoder              func(fps float64, bitrate int) h264.EncoderFactory
	SurfaceEncoder       func(fps float64, bitrate int) h264.SurfaceEncoderFactory
	SurfaceRegionEncoder func(fps float64, bitrate int) h264.SurfaceRegionEncoderFactory
	Decoder              h264.DecoderFactory
}

func configureServerVideo(c *rfb.ServerConfig, f VideoFactories, mode string, fps float64, bitrate int) error {
	if mode == "off" {
		return nil
	}
	if fps <= 0 || fps > 120 || math.IsNaN(fps) || bitrate <= 0 || bitrate > 100_000_000 {
		return fmt.Errorf("invalid video fps/bitrate")
	}
	switch mode {
	case "h264", "adaptive":
		if f.Encoder == nil {
			return fmt.Errorf("video mode %s requires optional hardware-enabled go-desktop binary", mode)
		}
		c.H264Encoder = f.Encoder(fps, bitrate)
	case "native", "native-adaptive":
		if f.SurfaceEncoder == nil {
			return fmt.Errorf("video mode %s requires optional hardware-enabled go-desktop binary", mode)
		}
		c.H264SurfaceEncoder = f.SurfaceEncoder(fps, bitrate)
	default:
		return fmt.Errorf("unknown video mode %q", mode)
	}
	if mode == "adaptive" || mode == "native-adaptive" {
		c.AdaptiveVideo = &rfb.AdaptiveVideoPolicy{}
	}
	return nil
}
func configureClientVideo(c *rfb.ClientConfig, f VideoFactories, mode string) error {
	switch mode {
	case "off":
		return nil
	case "h264":
		if f.Decoder == nil {
			return fmt.Errorf("H264 decoder requires optional hardware-enabled go-desktop binary")
		}
		c.H264Decoder = f.Decoder
		return nil
	default:
		return fmt.Errorf("unknown client video mode %q", mode)
	}
}

// validatePictureLatency keeps the option specific to the negotiated auto
// policy, rather than quietly ignoring it in other protocols or modes.
func validatePictureLatency(proto, mode string, target time.Duration) error {
	if target == 0 {
		return nil
	}
	if target < 25*time.Millisecond || target > 2*time.Second || proto != "session" || mode != "auto" {
		return fmt.Errorf("picture-latency requires Session video auto and a duration between 25ms and 2s")
	}
	return nil
}

// configureSessionVideo does not derive Session semantics from RFB's modes
// or policy. Only the optional host-provided codec factories are shared.
func configureSessionVideo(ctx context.Context, c *session.ServerConfig, f VideoFactories, logger *log.Logger, mode, list, node string, fps float64, bitrate int) error {
	if mode == "auto" {
		if math.IsNaN(fps) || fps < 1 || fps > 120 || bitrate < 1000 || bitrate > 100_000_000 {
			return fmt.Errorf("invalid auto video fps/bitrate")
		}
		codecs, err := parseVideoCodecs(list)
		if err != nil {
			return err
		}
		if f.Provider != nil {
			c.VideoProvider = f.Provider(node)
		}
		c.VideoCodecs, c.VideoFPS, c.VideoBitrate = codecs, fps, bitrate
		c.Hybrid = &session.AdaptiveVideoPolicy{Region: &session.RegionVideoPolicy{}}
		c.Pacing = &session.PacingPolicy{}
		c.AllowJPEG = true
		return nil
	}
	if multiMode(mode) {
		return configureMultiServer(ctx, c, f, logger, mode, list, node, fps, bitrate)
	}
	if mode == "off" {
		return nil
	}
	if fps <= 0 || fps > 120 || math.IsNaN(fps) || bitrate <= 0 || bitrate > 100_000_000 {
		return fmt.Errorf("invalid video fps/bitrate")
	}
	switch mode {
	case "native", "native-adaptive", "native-region":
		if f.SurfaceEncoder == nil {
			return fmt.Errorf("video mode %s requires optional hardware-enabled go-desktop binary", mode)
		}
		c.VideoEncoder = f.SurfaceEncoder(fps, bitrate)
		if mode == "native" {
			c.NativeVideoOnly = true
		} else {
			c.Hybrid = &session.AdaptiveVideoPolicy{}
			if mode == "native-region" {
				if f.SurfaceRegionEncoder == nil {
					return fmt.Errorf("native-region requires a native surface region encoder")
				}
				c.NativeRegionEncoder = f.SurfaceRegionEncoder(fps, bitrate)
				c.Hybrid.Region = &session.RegionVideoPolicy{}
			}
		}
	case "adaptive", "region":
		if f.Encoder == nil {
			return fmt.Errorf("video mode %s requires optional hardware-enabled go-desktop binary", mode)
		}
		c.CPUVideoEncoder = f.Encoder(fps, bitrate)
		c.Hybrid = &session.AdaptiveVideoPolicy{}
		if mode == "region" {
			c.Hybrid.Region = &session.RegionVideoPolicy{}
		}
	default:
		return fmt.Errorf("unknown Session video mode %q", mode)
	}
	if c.Hybrid != nil {
		c.VideoFPS, c.VideoBitrate = fps, bitrate
		c.Pacing = &session.PacingPolicy{}
	}
	return nil
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}
