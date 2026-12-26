//go:build linux && (amd64 || arm64)

package vaapi

import (
	"context"
	"errors"
	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/unix"
	"image"
	"testing"
	"unsafe"
)

func TestVPPDirectPoolCropAndOwnership(t *testing.T) {
	s, released, _ := source(t, nil)
	var importDestroyed, outputDestroyed, submits int
	synced := false
	d := &RenderDevice{node: "fixture", display: 22, importer: &Importer{display: 22, api: api{
		create: func(_ uintptr, format, w, h uint32, ids *uint32, n uint32, a *attribute, count uint32) int32 {
			if format == 1 {
				if w != 32 || h != 16 || n != 1 || a.Value != drmNV12 {
					t.Fatal("bad NV12 target")
				}
				*ids = 9
			} else {
				if format != vaRGB32 || w != 64 || h != 32 {
					t.Fatal("bad source import")
				}
				*ids = 7
			}
			return 0
		},
		destroy: func(_ uintptr, id *uint32, _ int32) int32 {
			if *id == 7 {
				if !synced {
					t.Fatal("source destroyed before sync")
				}
				importDestroyed++
			} else if *id == 9 {
				outputDestroyed++
			}
			return 0
		},
		sync: func(_ uintptr, id uint32) int32 {
			if id == 9 {
				synced = true
			}
			return 0
		},
	}}}
	a := vppAPI{
		createConfig: func(_ uintptr, p, e int32, _ uintptr, _ int32, id *uint32) int32 {
			if p != -1 || e != 10 {
				t.Fatal("bad VPP config")
			}
			*id = 1
			return 0
		},
		destroyConfig: func(uintptr, uint32) int32 { return 0 },
		createContext: func(_ uintptr, id uint32, w, h, flags int32, targets *uint32, n int32, c *uint32) int32 {
			if id != 1 || w != 32 || h != 16 || flags != 1 || *targets != 9 || n != 1 {
				t.Fatal("bad context")
			}
			*c = 2
			return 0
		},
		destroyContext: func(uintptr, uint32) int32 { return 0 },
		createBuffer: func(_ uintptr, c uint32, typ int32, size, n uint32, data unsafe.Pointer, id *uint32) int32 {
			v := (*procPipeline)(data)
			r := abiRect(v.SurfaceRegion)
			if c != 2 || typ != 41 || size != 224 || n != 1 || v.Surface != 7 || *r != (vaRectangle{X: 8, Y: 4, Width: 32, Height: 16}) || v.OutputColor != 2 || v.InputColor[1] != 2 || v.OutputColorProps[1] != 1 {
				t.Fatalf("bad VPP params %#v", v)
			}
			*id = 3
			return 0
		},
		destroyBuffer: func(uintptr, uint32) int32 { return 0 },
		begin: func(_ uintptr, c, id uint32) int32 {
			if c != 2 || id != 9 {
				t.Fatal("bad target")
			}
			synced = false
			return 0
		},
		render: func(_ uintptr, c uint32, b *uint32, n int32) int32 {
			if c != 2 || *b != 3 || n != 1 {
				t.Fatal("bad buffer")
			}
			submits++
			return 0
		},
		end: func(uintptr, uint32) int32 { return 0 },
	}
	ex := exportAPI{sync: func(_ uintptr, _ uint32) int32 { return 0 }, export: func(_ uintptr, id, mem, flags uint32, out *primeDescriptor) int32 {
		if id != 9 || !synced || mem != vaPrime2 {
			t.Fatal("not a synchronized VA target")
		}
		fd, e := unix.MemfdCreate("direct-vpp-output", unix.MFD_CLOEXEC)
		if e != nil {
			t.Fatal(e)
		}
		if e = unix.Ftruncate(fd, 32*16*3/2); e != nil {
			t.Fatal(e)
		}
		*out = primeDescriptor{FourCC: drmNV12, Width: 32, Height: 16, NumObjects: 1, NumLayers: 1}
		out.Objects[0] = primeObject{FD: int32(fd), Size: 32 * 16 * 3 / 2}
		out.Layers[0] = primeLayer{Format: drmNV12, Planes: 2, Pitch: [4]uint32{32, 32}, Offset: [4]uint32{0, 512}}
		return 0
	}}
	p, e := d.newProcessor(image.Pt(32, 16), 1, a, ex)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	out, e := p.Convert(ctx, s, image.Rect(8, 4, 40, 20))
	if e != nil {
		t.Fatal(e)
	}
	if submits != 1 || importDestroyed != 1 || *released != 0 {
		t.Fatal("ownership mismatch")
	}
	if _, e = p.Convert(ctx, s, image.Rectangle{}); !errors.Is(e, ErrPoolBusy) {
		t.Fatal("pool should backpressure", e)
	}
	if e = p.Close(); e == nil {
		t.Fatal("surface pool destroyed with outstanding export")
	}
	if e = out.Use(ctx, func(d frame.SurfaceDesc, h any) error {
		if d.Format != frame.SurfaceNV12 || d.Size != image.Pt(32, 16) || len(h.(frame.DMABufHandle).Planes) != 2 {
			t.Fatal("bad output")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e = out.Close(); e != nil {
		t.Fatal(e)
	}
	if e = p.Close(); e != nil {
		t.Fatal(e)
	}
	if outputDestroyed != 1 || d.processors != 0 {
		t.Fatal("VPP not released")
	}
	s.Close()
	if *released != 1 {
		t.Fatal("source lease not released")
	}
}

//go:nocheckptr
func abiRect(p uintptr) *vaRectangle { return (*vaRectangle)(unsafe.Pointer(p)) }
