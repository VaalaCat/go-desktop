//go:build windows && (amd64 || arm64)

package nativecapture

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/VaalaCat/go-desktop/desktop"
	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/windows"
)

// WGC uses the public WinRT ABI as defined by Windows.Graphics.Capture and
// Windows.Graphics.Capture.Interop.h (Windows 10 1903+). No GDI, screen crop,
// private APIs or external native binary. The free-threaded pool signals one
// bounded capture worker; it never runs user code in native callbacks.
var (
	wgcInterop      = guid{0x3628e81b, 0x3cac, 0x4c60, [8]byte{0xb7, 0xf4, 0x23, 0xce, 0x0e, 0x0c, 0x33, 0x56}}
	wgcItem         = guid{0x79c3f95b, 0x31f7, 0x4ec2, [8]byte{0xa4, 0x64, 0x63, 0x2e, 0xf5, 0xd3, 0x07, 0x60}}
	wgcPoolStatics2 = guid{0x589b103f, 0x6bbc, 0x5df5, [8]byte{0xa9, 0x91, 0x02, 0xe2, 0x8b, 0x3b, 0x66, 0xd5}}
	wgcSession2     = guid{0x2c39ae40, 0x7d2e, 0x5044, [8]byte{0x80, 0x4e, 0x8b, 0x67, 0x99, 0xd4, 0xcf, 0x9e}}
	wgcDXGIInterop  = guid{0xa9b3d012, 0x3df2, 0x4ee3, [8]byte{0xb8, 0xd1, 0x86, 0x95, 0xf4, 0x57, 0xd3, 0xc1}}
	wgcAdapter1     = guid{0x29038f61, 0x3839, 0x4626, [8]byte{0x91, 0xfd, 0x08, 0x68, 0x79, 0x01, 0x1a, 0x05}}
	wgcClosable     = guid{0x30d5a829, 0x7fa4, 0x4026, [8]byte{0x83, 0xbb, 0xd7, 0x5b, 0xae, 0x4e, 0xa9, 0x9e}}
	wgcIUnknown     = guid{0, 0, 0, [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	wgcIAgile       = guid{0x94ea2b94, 0xe9cc, 0x49e0, [8]byte{0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90}}
	wgcRuntime      = windows.NewLazySystemDLL("combase.dll")
	wgcRoInit       = wgcRuntime.NewProc("RoInitialize")
	wgcRoUninit     = wgcRuntime.NewProc("RoUninitialize")
	wgcRoFactory    = wgcRuntime.NewProc("RoGetActivationFactory")
	wgcString       = wgcRuntime.NewProc("WindowsCreateString")
	wgcDeleteString = wgcRuntime.NewProc("WindowsDeleteString")
	wgcBridge       = windows.NewLazySystemDLL("d3d11.dll").NewProc("CreateDirect3D11DeviceFromDXGIDevice")
	wgcOle          = windows.NewLazySystemDLL("ole32.dll")
	wgcAlloc        = wgcOle.NewProc("CoTaskMemAlloc")
	wgcFree         = wgcOle.NewProc("CoTaskMemFree")
)

func wgcFactory(name string, iid *guid) (uintptr, error) {
	p, e := windows.UTF16FromString(name)
	if e != nil {
		return 0, e
	}
	var h, f uintptr
	result, _, _ := wgcString.Call(uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)-1), uintptr(unsafe.Pointer(&h)))
	runtime.KeepAlive(p)
	if e = hr("WindowsCreateString", result); e != nil {
		return 0, e
	}
	defer wgcDeleteString.Call(h)
	result, _, _ = wgcRoFactory.Call(h, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&f)))
	runtime.KeepAlive(iid)
	if e = hr("RoGetActivationFactory", result); e != nil {
		return 0, e
	}
	if f == 0 {
		return 0, desktop.ErrUnsupportedTarget
	}
	return f, nil
}
func wgcClose(p uintptr) {
	if p == 0 {
		return
	}
	if c, e := qi(p, &wgcClosable); e == nil {
		com(c, 6)
		release(c)
	}
	release(p)
}

type wgcSize struct{ Width, Height int32 }

func (s wgcSize) pack() uintptr {
	return uintptr(uint64(uint32(s.Width)) | uint64(uint32(s.Height))<<32)
}
func (s wgcSize) point() image.Point { return image.Pt(int(s.Width), int(s.Height)) }
func (s wgcSize) valid(maxPixels int) bool {
	return s.Width > 0 && s.Height > 0 && s.Width <= 65535 && s.Height <= 65535 && int64(s.Width)*int64(s.Height) <= int64(maxPixels) && int64(s.Width)*int64(s.Height) <= frame.DefaultMaxPixels
}

// TypedEventHandler parameterized IID is a deterministic WinRT namespace
// SHA-1 UUID over the declared type signature. Delegates are allocated in
// native memory; Go state remains in a private map until COM releases it.
func wgcDelegateIID(signature string) guid {
	namespace := [16]byte{0x11, 0xf4, 0x7a, 0xd5, 0x7b, 0x73, 0x42, 0xc0, 0xab, 0xae, 0x87, 0x8b, 0x1e, 0x16, 0xad, 0xee}
	h := sha1.New()
	h.Write(namespace[:])
	h.Write([]byte(signature))
	v := h.Sum(nil)
	v[6] = (v[6] & 0x0f) | 0x50
	v[8] = (v[8] & 0x3f) | 0x80
	var b [8]byte
	copy(b[:], v[8:16])
	return guid{binary.BigEndian.Uint32(v[:4]), binary.BigEndian.Uint16(v[4:6]), binary.BigEndian.Uint16(v[6:8]), b}
}

var wgcFrameEventIID = wgcDelegateIID("pinterface({9de1c535-6ae1-11e0-84e1-18a905bcc53f};rc(Windows.Graphics.Capture.Direct3D11CaptureFramePool;{24eb6d22-1975-422e-82e7-780dbd8ddf24});cinterface(IInspectable))")
var wgcClosedEventIID = wgcDelegateIID("pinterface({9de1c535-6ae1-11e0-84e1-18a905bcc53f};rc(Windows.Graphics.Capture.GraphicsCaptureItem;{79c3f95b-31f7-4ec2-a464-632ef5d30760});cinterface(IInspectable))")

type wgcDelegateState struct {
	refs   uint32
	iid    guid
	invoke func()
}

var wgcDelegates = struct {
	sync.Mutex
	m map[uintptr]*wgcDelegateState
}{m: make(map[uintptr]*wgcDelegateState)}
var wgcVTableOnce sync.Once
var wgcVTable [4]uintptr

func wgcQuery(this, requested, out uintptr) uintptr {
	if requested == 0 || out == 0 {
		return 0x80004003
	}
	*(*uintptr)(unsafe.Pointer(out)) = 0
	id := *(*guid)(unsafe.Pointer(requested))
	wgcDelegates.Lock()
	defer wgcDelegates.Unlock()
	d := wgcDelegates.m[this]
	if d == nil || id != wgcIUnknown && id != wgcIAgile && id != d.iid {
		return 0x80004002
	}
	d.refs++
	*(*uintptr)(unsafe.Pointer(out)) = this
	return 0
}
func wgcAddRef(this uintptr) uintptr {
	wgcDelegates.Lock()
	defer wgcDelegates.Unlock()
	if d := wgcDelegates.m[this]; d != nil {
		d.refs++
		return uintptr(d.refs)
	}
	return 0
}
func wgcRelease(this uintptr) uintptr {
	wgcDelegates.Lock()
	d := wgcDelegates.m[this]
	if d == nil {
		wgcDelegates.Unlock()
		return 0
	}
	d.refs--
	n := d.refs
	if n == 0 {
		delete(wgcDelegates.m, this)
	}
	wgcDelegates.Unlock()
	if n == 0 {
		wgcFree.Call(this)
	}
	return uintptr(n)
}
func wgcInvoke(this, sender, args uintptr) uintptr {
	wgcDelegates.Lock()
	d := wgcDelegates.m[this]
	wgcDelegates.Unlock()
	if d != nil {
		d.invoke()
	}
	return 0
}
func wgcDelegate(iid guid, invoke func()) (uintptr, error) {
	wgcVTableOnce.Do(func() {
		wgcVTable = [4]uintptr{syscall.NewCallback(wgcQuery), syscall.NewCallback(wgcAddRef), syscall.NewCallback(wgcRelease), syscall.NewCallback(wgcInvoke)}
	})
	p, _, _ := wgcAlloc.Call(unsafe.Sizeof(uintptr(0)))
	if p == 0 {
		return 0, fmt.Errorf("nativecapture: allocate WGC delegate")
	}
	*(*uintptr)(unsafe.Pointer(p)) = uintptr(unsafe.Pointer(&wgcVTable[0]))
	wgcDelegates.Lock()
	wgcDelegates.m[p] = &wgcDelegateState{refs: 1, iid: iid, invoke: invoke}
	wgcDelegates.Unlock()
	return p, nil
}

// WindowCapture is the strict native WGC source. It uses GPU leases and the
// existing on-demand CPU readback path. It does not expose global input.
type WindowCapture struct {
	*capture
	gone *atomic.Bool
}

func (c *WindowCapture) Alive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gone != nil && !c.gone.Load() && !c.closed && c.err == nil
}
func (c *WindowCapture) Backend() string { return "Windows.Graphics.Capture (window-scoped D3D11)" }
func OpenWindow(ctx context.Context, hwnd uintptr, maxPixels int, fps float64) (*WindowCapture, error) {
	if hwnd == 0 || fps < 1 || fps > 120 || math.IsNaN(fps) {
		return nil, desktop.ErrTargetUnavailable
	}
	if maxPixels <= 0 {
		maxPixels = frame.DefaultMaxPixels
	}
	c := &capture{id: captureIDs.Add(1), done: make(chan struct{}), slots: make(chan struct{}, 3)}
	for i := 0; i < 3; i++ {
		c.slots <- struct{}{}
	}
	life, stop := context.WithCancel(context.Background())
	c.stop = stop
	gone := new(atomic.Bool)
	go c.pumpWindow(life, hwnd, maxPixels, time.Duration(float64(time.Second)/fps), gone)
	for {
		f, ch, e := c.SnapshotSurface(ctx)
		if e == nil {
			f.Close()
			return &WindowCapture{c, gone}, nil
		}
		if ch == nil {
			c.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			c.Close()
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

func wgcD3D() (*device, uintptr, error) {
	x := &device{}
	var feature uint32
	res, _, _ := d3d.Call(0, 1, 0, 0x20, 0, 0, 7, uintptr(unsafe.Pointer(&x.dev)), uintptr(unsafe.Pointer(&feature)), uintptr(unsafe.Pointer(&x.imm)))
	if e := hr("D3D11CreateDevice WGC", res); e != nil {
		x.close()
		return nil, 0, e
	}
	if x.dev == 0 || x.imm == 0 {
		x.close()
		return nil, 0, frame.ErrSurfaceUnavailable
	}
	var bridge uintptr
	success := false
	defer func() {
		if !success {
			release(bridge)
			x.close()
		}
	}()
	dxgi, e := qi(x.dev, &dxgiDeviceIID)
	if e != nil {
		return nil, 0, e
	}
	defer release(dxgi)
	var ad uintptr
	if e = hr("GetAdapter WGC", com(dxgi, 7, uintptr(unsafe.Pointer(&ad)))); e != nil || ad == 0 {
		return nil, 0, frame.ErrSurfaceUnavailable
	}
	defer release(ad)
	ad1, e := qi(ad, &wgcAdapter1)
	if e != nil {
		return nil, 0, e
	}
	defer release(ad1)
	var desc adapterDesc
	if e = hr("GetDesc1 WGC", com(ad1, 10, uintptr(unsafe.Pointer(&desc)))); e != nil {
		return nil, 0, e
	}
	x.luid = uint64(uint32(desc.LUIDHigh))<<32 | uint64(desc.LUIDLow)
	if e = wgcBridge.Find(); e != nil {
		return nil, 0, e
	}
	res, _, _ = wgcBridge.Call(dxgi, uintptr(unsafe.Pointer(&bridge)))
	if e = hr("CreateDirect3D11DeviceFromDXGIDevice", res); e != nil || bridge == 0 {
		return nil, 0, frame.ErrSurfaceUnavailable
	}
	q := [2]uint32{}
	if e = hr("CreateQuery WGC", com(x.dev, 24, uintptr(unsafe.Pointer(&q)), uintptr(unsafe.Pointer(&x.query)))); e != nil || x.query == 0 {
		return nil, 0, frame.ErrSurfaceUnavailable
	}
	success = true
	return x, bridge, nil
}

func (c *capture) pumpWindow(ctx context.Context, hwnd uintptr, maxPixels int, interval time.Duration, gone *atomic.Bool) {
	defer close(c.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fail := func(e error) {
		if ctx.Err() == nil {
			c.fail(e)
		}
	}
	for _, p := range []*windows.LazyProc{wgcRoInit, wgcRoUninit, wgcRoFactory, wgcString, wgcDeleteString, wgcAlloc, wgcFree, d3d} {
		if e := p.Find(); e != nil {
			fail(e)
			return
		}
	}
	res, _, _ := wgcRoInit.Call(1)
	if e := hr("RoInitialize", res); e != nil {
		fail(e)
		return
	}
	defer wgcRoUninit.Call()
	x, bridge, e := wgcD3D()
	if e != nil {
		fail(e)
		return
	}
	defer x.close()
	defer release(bridge)
	interop, e := wgcFactory("Windows.Graphics.Capture.GraphicsCaptureItem", &wgcInterop)
	if e != nil {
		fail(e)
		return
	}
	defer release(interop)
	var item uintptr
	if e = hr("CreateForWindow", com(interop, 3, hwnd, uintptr(unsafe.Pointer(&wgcItem)), uintptr(unsafe.Pointer(&item)))); e != nil || item == 0 {
		fail(fmt.Errorf("%w: WGC item: %v", desktop.ErrTargetUnavailable, e))
		return
	}
	defer release(item)
	var size wgcSize
	if e = hr("GraphicsCaptureItem.Size", com(item, 7, uintptr(unsafe.Pointer(&size)))); e != nil || !size.valid(maxPixels) {
		fail(desktop.ErrTargetUnavailable)
		return
	}
	poolFactory, e := wgcFactory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &wgcPoolStatics2)
	if e != nil {
		fail(e)
		return
	}
	defer release(poolFactory)
	var pool uintptr
	if e = hr("CreateFreeThreaded", com(poolFactory, 6, bridge, 87, 2, size.pack(), uintptr(unsafe.Pointer(&pool)))); e != nil || pool == 0 {
		fail(fmt.Errorf("%w: WGC frame pool: %v", desktop.ErrUnsupportedTarget, e))
		return
	}
	defer wgcClose(pool)
	var session uintptr
	if e = hr("CreateCaptureSession", com(pool, 10, item, uintptr(unsafe.Pointer(&session)))); e != nil || session == 0 {
		fail(desktop.ErrUnsupportedTarget)
		return
	}
	defer wgcClose(session)
	// The scoped window source does not request global cursor or border removal.
	if sess2, e := qi(session, &wgcSession2); e == nil {
		com(sess2, 7, 0)
		release(sess2)
	}
	arrived := make(chan struct{}, 1)
	closed := make(chan struct{}, 1)
	wake := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	frameDelegate, e := wgcDelegate(wgcFrameEventIID, func() { wake(arrived) })
	if e != nil {
		fail(e)
		return
	}
	defer release(frameDelegate)
	var frameToken int64
	if e = hr("FrameArrived", com(pool, 8, frameDelegate, uintptr(unsafe.Pointer(&frameToken)))); e != nil {
		fail(e)
		return
	}
	defer com(pool, 9, uintptr(frameToken))
	closedDelegate, e := wgcDelegate(wgcClosedEventIID, func() { gone.Store(true); wake(closed) })
	if e != nil {
		fail(e)
		return
	}
	defer release(closedDelegate)
	var closedToken int64
	if e = hr("GraphicsCaptureItem.Closed", com(item, 8, closedDelegate, uintptr(unsafe.Pointer(&closedToken)))); e != nil {
		fail(e)
		return
	}
	defer com(item, 9, uintptr(closedToken))
	if e = hr("StartCapture", com(session, 6)); e != nil {
		fail(e)
		return
	}
	var seq uint64
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-closed:
			fail(desktop.ErrTargetUnavailable)
			return
		case <-arrived:
		}
		if gone.Load() {
			fail(desktop.ErrTargetUnavailable)
			return
		}
		if wait := time.Until(last.Add(interval)); !last.IsZero() && wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-closed:
				t.Stop()
				fail(desktop.ErrTargetUnavailable)
				return
			case <-t.C:
			}
		}
		var f uintptr
		// Drain at most the configured frame pool depth to keep only the newest
		// captured content and to never hold stale frames while backpressured.
		for i := 0; i < 2; i++ {
			var next uintptr
			if e = hr("TryGetNextFrame", com(pool, 7, uintptr(unsafe.Pointer(&next)))); e != nil {
				wgcClose(f)
				fail(e)
				return
			}
			if next == 0 {
				break
			}
			wgcClose(f)
			f = next
		}
		if f == 0 {
			continue
		}
		var actual wgcSize
		e = hr("ContentSize", com(f, 8, uintptr(unsafe.Pointer(&actual))))
		if e != nil || !actual.valid(maxPixels) {
			wgcClose(f)
			fail(desktop.ErrTargetUnavailable)
			return
		}
		if actual != size {
			wgcClose(f)
			if e = hr("Recreate", com(pool, 6, bridge, 87, 2, actual.pack())); e != nil {
				fail(e)
				return
			}
			size = actual
			continue
		}
		select {
		case <-ctx.Done():
			wgcClose(f)
			return
		case <-closed:
			wgcClose(f)
			fail(desktop.ErrTargetUnavailable)
			return
		case <-c.slots:
		default:
			wgcClose(f)
			c.mu.Lock()
			c.stats.Superseded++
			c.mu.Unlock()
			continue
		}
		out, e := c.copyWindowFrame(ctx, x, f, actual.point(), seq+1)
		wgcClose(f)
		if out.Surface == nil {
			c.slots <- struct{}{}
		}
		if e != nil {
			out.Close()
			fail(e)
			return
		}
		if gone.Load() {
			out.Close()
			fail(desktop.ErrTargetUnavailable)
			return
		}
		seq++
		last = time.Now()
		c.mu.Lock()
		c.stats.Frames = seq
		c.stats.Last = out.Time
		c.mu.Unlock()
		e = c.store.Publish(out)
		out.Close()
		if e != nil {
			return
		}
	}
}

func (c *capture) copyWindowFrame(ctx context.Context, x *device, f uintptr, size image.Point, seq uint64) (out frame.SurfaceFrame, err error) {
	var surface uintptr
	if e := hr("Frame.Surface", com(f, 6, uintptr(unsafe.Pointer(&surface)))); e != nil || surface == 0 {
		return out, frame.ErrSurfaceUnavailable
	}
	defer release(surface)
	access, e := qi(surface, &wgcDXGIInterop)
	if e != nil {
		return out, e
	}
	defer release(access)
	var src uintptr
	if e = hr("GetInterface(ID3D11Texture2D)", com(access, 3, uintptr(unsafe.Pointer(&textureIID)), uintptr(unsafe.Pointer(&src)))); e != nil || src == 0 {
		return out, frame.ErrSurfaceUnavailable
	}
	defer release(src)
	var sd textureDesc
	com(src, 10, uintptr(unsafe.Pointer(&sd)))
	if int(sd.Width) < size.X || int(sd.Height) < size.Y || sd.Format != 87 || sd.Mips != 1 || sd.ArraySize != 1 || sd.SampleCount != 1 {
		return out, frame.ErrSurfaceUnavailable
	}
	desc := textureDesc{Width: uint32(size.X), Height: uint32(size.Y), Mips: 1, ArraySize: 1, Format: 87, SampleCount: 1, BindFlags: d3d11BindShaderResource | d3d11BindRenderTarget, MiscFlags: d3d11ResourceMiscShared}
	var dst uintptr
	if e = hr("CreateTexture2D WGC", com(x.dev, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&dst)))); e != nil || dst == 0 {
		return out, frame.ErrSurfaceUnavailable
	}
	keep := false
	defer func() {
		if !keep {
			release(dst)
		}
	}()
	r, e := qi(dst, &resourceIID)
	if e != nil {
		return out, e
	}
	defer release(r)
	var shared uintptr
	if e = hr("GetSharedHandle WGC", com(r, 8, uintptr(unsafe.Pointer(&shared)))); e != nil || shared == 0 {
		return out, frame.ErrSurfaceUnavailable
	}
	if int(sd.Width) == size.X && int(sd.Height) == size.Y {
		com(x.imm, 47, dst, src)
	} else {
		box := boxNative{Right: uint32(size.X), Bottom: uint32(size.Y), Back: 1}
		com(x.imm, 46, dst, 0, 0, 0, 0, src, 0, uintptr(unsafe.Pointer(&box)))
	}
	com(x.imm, 28, x.query)
	deadline := time.Now().Add(3 * time.Second)
	for {
		var done uint32
		hrv := com(x.imm, 29, x.query, uintptr(unsafe.Pointer(&done)), 4, 0)
		if e = hr("GetData WGC", hrv); e != nil {
			return out, e
		}
		if hrv == 0 && done != 0 {
			break
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if time.Now().After(deadline) {
			return out, fmt.Errorf("nativecapture: WGC GPU fence timeout")
		}
		time.Sleep(time.Millisecond)
	}
	com(x.dev, 1)
	lease, e := frame.NewSurface(frame.SurfaceDesc{Kind: frame.SurfaceD3D11Texture, Format: frame.SurfaceBGRA, Size: size, Device: fmt.Sprintf("D3D11-adapter-luid-%016x", x.luid)}, frame.D3D11TextureHandle{Device: x.dev, Texture: dst, SharedHandle: shared, AdapterLUID: x.luid, Capture: frame.D3D11CaptureEvidence{CaptureID: c.id, Sequence: seq}}, nil, func() { release(dst); release(x.dev); c.slots <- struct{}{} })
	if e != nil {
		release(x.dev)
		return out, e
	}
	keep = true
	return frame.SurfaceFrame{Surface: lease, Sequence: seq, Time: time.Now()}, nil
}
