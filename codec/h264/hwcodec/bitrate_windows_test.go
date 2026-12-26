//go:build windows && (amd64 || arm64)

package hwcodec

import (
	"errors"
	"testing"

	sys "github.com/VaalaCat/go-desktop/codec/h264/hwcodec/internal/mfapi"
	"github.com/VaalaCat/go-desktop/codec/video"
)

type fakeMeanBitrateAPI struct {
	supported, modifiable, result sys.HRESULT
	writes                        int
}

func (a *fakeMeanBitrateAPI) IsSupported(k *sys.GUID) sys.HRESULT {
	if k != &sys.CODECAPI_AVEncCommonMeanBitRate {
		panic("unexpected property")
	}
	return a.supported
}
func (a *fakeMeanBitrateAPI) IsModifiable(k *sys.GUID) sys.HRESULT {
	if k != &sys.CODECAPI_AVEncCommonMeanBitRate {
		panic("unexpected property")
	}
	return a.modifiable
}
func (a *fakeMeanBitrateAPI) SetValue(k *sys.GUID, v *sys.VARIANT) sys.HRESULT {
	if k != &sys.CODECAPI_AVEncCommonMeanBitRate || *v != sys.VariantUI4(1500000) {
		panic("unexpected value")
	}
	a.writes++
	return a.result
}

func TestMFMeanBitrateChecksModifiability(t *testing.T) {
	const failure sys.HRESULT = 0x80004005
	for _, tc := range []struct {
		api               fakeMeanBitrateAPI
		writes            int
		unsupported, fail bool
	}{
		{fakeMeanBitrateAPI{supported: sys.S_FALSE}, 0, true, true},
		{fakeMeanBitrateAPI{modifiable: sys.S_FALSE}, 0, true, true},
		{fakeMeanBitrateAPI{result: failure}, 1, false, true},
		{fakeMeanBitrateAPI{}, 1, false, false},
	} {
		err := setMFMeanBitrate(&tc.api, 1500000)
		if tc.api.writes != tc.writes || errors.Is(err, video.ErrUnsupported) != tc.unsupported || (err != nil) != tc.fail {
			t.Fatalf("case %+v: %v", tc, err)
		}
	}
}
