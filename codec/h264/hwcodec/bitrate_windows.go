//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"context"
	"fmt"
	"unsafe"

	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/video"
)

var _ video.BitrateController = (*mfVideoEncoder)(nil)
var _ video.BitrateController = (*mfQueuedAV1Encoder)(nil)

func (e *mfVideoEncoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.packet != nil {
		return video.ErrAgain
	}
	if err := e.core.SetBitrate(ctx, bitsPerSecond); err != nil {
		return err
	}
	e.cfg.Bitrate = bitsPerSecond
	return nil
}

func (e *mfQueuedAV1Encoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.pending.Len() != 0 {
		return video.ErrAgain
	}
	if err := e.core.SetBitrate(ctx, bitsPerSecond); err != nil {
		return err
	}
	e.cfg.Bitrate = bitsPerSecond
	return nil
}

func (e *mfSurfaceEncoder) SetBitrate(ctx context.Context, bitsPerSecond int) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.failed {
		return video.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := video.ValidateBitrate(bitsPerSecond); err != nil {
		return err
	}
	if e.o.Bitrate == bitsPerSecond {
		return nil
	}
	// The actual source-device transform is opened lazily. Update its
	// initial configuration without creating a second temporary device.
	if e.transform == nil {
		e.o.Bitrate = bitsPerSecond
		return nil
	}
	err := e.worker.run(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var api *sys.ICodecAPI
		if hr := e.transform.t.Unknown().QueryInterface(&sys.IID_ICodecAPI, unsafe.Pointer(&api)); hr != sys.S_OK || api == nil {
			return video.ErrUnsupported
		}
		defer api.Release()
		return setMFMeanBitrate(api, bitsPerSecond)
	})
	if err != nil {
		return err
	}
	e.o.Bitrate = bitsPerSecond
	return nil
}

// Driver modifiability is checked on the actual configured MFT, not inferred
// from registration or the fact that a property can be set before activation.
type meanBitrateAPI interface {
	IsSupported(*sys.GUID) sys.HRESULT
	IsModifiable(*sys.GUID) sys.HRESULT
	SetValue(*sys.GUID, *sys.VARIANT) sys.HRESULT
}

func setMFMeanBitrate(api meanBitrateAPI, bitsPerSecond int) error {
	k := &sys.CODECAPI_AVEncCommonMeanBitRate
	if api.IsSupported(k) != sys.S_OK || api.IsModifiable(k) != sys.S_OK {
		return video.ErrUnsupported
	}
	v := sys.VariantUI4(uint32(bitsPerSecond))
	if hr := api.SetValue(k, &v); hr != sys.S_OK {
		// It is unsafe to assume a failed write left the codec intact, so
		// distinguish it from a read-only/unsupported preflight.
		return fmt.Errorf("hwcodec: dynamic mean bitrate: %s", hr)
	}
	return nil
}
