//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"github.com/VaalaCat/go-desktop/codec/video"
	"github.com/VaalaCat/go-desktop/media"
	"image"
	"testing"
)

func TestGenericVARegionConfigUsesRealCropEncoder(t *testing.T) {
	for _, codec := range []media.Codec{media.H264, media.H265, media.AV1} {
		roi := image.Rect(16, 16, 80, 64)
		source := image.Pt(128, 96)
		enc, e := OpenNativeVideoEncoder(context.Background(), "", video.EncoderConfig{Codec: codec, Native: true, Size: roi.Size(), Region: roi, SourceSize: source})
		if e != nil {
			t.Fatal(e)
		}
		d := enc.(*nativeVideoEncoder).enc
		if d.source != source || d.size != roi.Size() || d.roi != roi || d.format != codec || d.dev != nil {
			t.Fatal("not direct region path")
		}
		if e = enc.Close(); e != nil {
			t.Fatal(e)
		}
	}
}
