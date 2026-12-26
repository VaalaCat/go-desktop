//go:build linux && !android

package wayland

import (
	"context"
	"fmt"
	"image"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VaalaCat/go-desktop/frame"
	"golang.org/x/sys/unix"
)

// Fixture models allocation with ordinary memfd, NOT GPU DMA-BUF. The real
// capture wire path, SCM_RIGHTS, immutable per-frame FD ownership and lazy
// CPU readback are exercised without requiring a DRM device.
type fakeNativeAllocator struct{ readbacks, resources, released atomic.Int32 }

func (a *fakeNativeAllocator) alloc(size image.Point, format uint32, mods []uint64, slots chan struct{}) (nativeResource, error) {
	fd, e := unix.MemfdCreate("godesktop-native-lease-fixture", unix.MFD_CLOEXEC)
	if e != nil {
		return nil, e
	}
	if e = unix.Ftruncate(fd, int64(size.X*size.Y*4)); e != nil {
		_ = unix.Close(fd)
		return nil, e
	}
	a.resources.Add(1)
	return &fakeNativeBuffer{a: a, size: size, handle: frame.DMABufHandle{FourCC: format, Modifier: mods[0], Planes: []frame.DMABufPlane{{FD: fd, Stride: uint32(size.X * 4)}}}, slots: slots}, nil
}
func (a *fakeNativeAllocator) deviceID() string { return "mock-test-not-drm" }
func (a *fakeNativeAllocator) release()         { a.released.Add(1) }

type fakeNativeBuffer struct {
	a      *fakeNativeAllocator
	size   image.Point
	handle frame.DMABufHandle
	slots  chan struct{}
	once   sync.Once
}

func (b *fakeNativeBuffer) nativeHandle() frame.DMABufHandle { return b.handle }
func (b *fakeNativeBuffer) release() {
	b.once.Do(func() { _ = unix.Close(b.handle.Planes[0].FD); b.a.resources.Add(-1); <-b.slots })
}
func (b *fakeNativeBuffer) readback(ctx context.Context, invert bool) (*frame.Buffer, error) {
	b.a.readbacks.Add(1)
	f, e := frame.New(b.size.X, b.size.Y, 0)
	if e != nil {
		return nil, e
	}
	for y := 0; y < b.size.Y; y++ {
		src := y
		if invert {
			src = b.size.Y - 1 - y
		}
		row := f.Row(y, 0, b.size.X)
		if n, e := unix.Pread(b.handle.Planes[0].FD, row, int64(src*len(row))); e != nil || n != len(row) {
			return nil, fmt.Errorf("fixture readback: %d %v", n, e)
		}
	}
	return f, nil
}

type fixtureReader struct {
	c   *net.UnixConn
	buf []byte
	fds []int
}

func (r *fixtureReader) recv() (event, error) {
	for {
		if len(r.buf) >= 8 {
			id, tag := order.Uint32(r.buf), order.Uint32(r.buf[4:])
			size := int(tag >> 16)
			if size < 8 || size%4 != 0 {
				return event{}, fmt.Errorf("invalid fixture request")
			}
			if len(r.buf) >= size {
				ev := event{id: id, op: uint16(tag), body: append(message(nil), r.buf[8:size]...)}
				r.buf = r.buf[size:]
				return ev, nil
			}
		}
		var data [4096]byte
		oob := make([]byte, unix.CmsgSpace(16*4))
		n, on, flags, _, e := r.c.ReadMsgUnix(data[:], oob)
		if e != nil {
			return event{}, e
		}
		if flags&unix.MSG_CTRUNC != 0 {
			return event{}, fmt.Errorf("fixture ancillary truncated")
		}
		if on > 0 {
			cms, e := unix.ParseSocketControlMessage(oob[:on])
			if e != nil {
				return event{}, e
			}
			for _, cm := range cms {
				fds, e := unix.ParseUnixRights(&cm)
				if e != nil {
					return event{}, e
				}
				r.fds = append(r.fds, fds...)
			}
		}
		r.buf = append(r.buf, data[:n]...)
	}
}
func socketWires(t *testing.T) (*wire, *wire, *fixtureReader) {
	t.Helper()
	pair, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		t.Fatal(e)
	}
	var ws [2]*wire
	for i, fd := range pair {
		f := os.NewFile(uintptr(fd), "fixture-wayland")
		c, e := net.FileConn(f)
		_ = f.Close()
		if e != nil {
			t.Fatal(e)
		}
		wc := c.(*net.UnixConn)
		_ = wc.SetReadDeadline(time.Now().Add(3 * time.Second))
		ws[i] = newWire(wc)
	}
	ws[0].next = 10
	reader := &fixtureReader{c: ws[1].conn}
	t.Cleanup(func() {
		_ = ws[0].close()
		_ = ws[1].close()
		for _, fd := range reader.fds {
			_ = unix.Close(fd)
		}
	})
	return ws[0], ws[1], reader
}
func nativeFixture(d *captured, s *wire, r *fixtureReader, count int) error {
	for i := 0; i < count; i++ {
		req, e := r.recv()
		if e != nil {
			return e
		}
		if req.id != d.manager || req.op != 0 {
			return fmt.Errorf("expected capture_output")
		}
		fid, _ := req.body.u(0)
		if e = s.send(fid, 0, words(1, 2, 2, 8)); e != nil {
			return e
		}
		if e = s.send(fid, 5, words(drmARGB8888, 2, 2)); e != nil {
			return e
		}
		if e = s.send(fid, 6, nil); e != nil {
			return e
		}
		params, e := r.recv()
		if e != nil {
			return e
		}
		if params.id != d.native.dmabuf || params.op != 1 {
			return fmt.Errorf("expected create_params")
		}
		pid, _ := params.body.u(0)
		add, e := r.recv()
		if e != nil {
			return e
		}
		if add.id != pid || add.op != 1 || len(r.fds) != 1 {
			return fmt.Errorf("expected DMA-BUF plane fd")
		}
		fd := r.fds[0]
		r.fds = r.fds[1:]
		if e = add.body.require(5); e != nil {
			unix.Close(fd)
			return e
		}
		stride, _ := add.body.u(2)
		if stride != 8 {
			unix.Close(fd)
			return fmt.Errorf("plane stride")
		}
		// Model compositor writing into imported storage before ready, two
		// distinct rows and different frames.
		marker := byte(20 + i)
		pix := []byte{marker, 0, 0, 255, marker, 0, 0, 255, marker + 50, 0, 0, 255, marker + 50, 0, 0, 255}
		if n, e := unix.Pwrite(fd, pix, 0); e != nil || n != len(pix) {
			unix.Close(fd)
			return fmt.Errorf("fixture imported fd write %d %v", n, e)
		}
		_ = unix.Close(fd)
		create, e := r.recv()
		if e != nil {
			return e
		}
		if create.id != pid || create.op != 2 {
			return fmt.Errorf("expected params.create")
		}
		bid := uint32(0xff000001 + i)
		if e = s.send(pid, 0, words(bid)); e != nil {
			return e
		}
		destroy, e := r.recv()
		if e != nil {
			return e
		}
		if destroy.id != pid || destroy.op != 0 {
			return fmt.Errorf("params not released")
		}
		copy, e := r.recv()
		if e != nil {
			return e
		}
		want := uint16(0)
		if i > 0 {
			want = 2
		}
		if copy.id != fid || copy.op != want {
			return fmt.Errorf("expected full then damage capture")
		}
		if e = s.send(fid, 1, words(uint32(i&1))); e != nil {
			return e
		} // test y-invert metadata
		if e = s.send(fid, 2, words(0, 0, 0)); e != nil {
			return e
		}
		rel, e := r.recv()
		if e != nil {
			return e
		}
		if rel.id != bid || rel.op != 0 {
			return fmt.Errorf("server wl_buffer not destroyed")
		}
		rel, e = r.recv()
		if e != nil {
			return e
		}
		if rel.id != fid || rel.op != 1 {
			return fmt.Errorf("frame not destroyed")
		}
	}
	return nil
}
func TestNativeCaptureWireAndLeases(t *testing.T) {
	client, server, reader := socketWires(t)
	allocator := &fakeNativeAllocator{}
	n := newNativeState(allocator, 4, 3)
	n.modifiers[drmARGB8888] = []uint64{drmModifierLinear}
	r := &registry{wire: client, outputs: map[uint32]*output{3: {id: 3}}}
	d := &captured{registry: r, manager: 2, outputID: 3, native: n, max: 128}
	done := make(chan error, 1)
	go func() { done <- nativeFixture(d, server, reader, 2) }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if e := d.copyNativeFrame(false); e != nil {
		t.Fatal(e)
	}
	a, ch, e := d.SnapshotSurface(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	if e = d.copyNativeFrame(true); e != nil {
		t.Fatal(e)
	}
	select {
	case <-ch:
	default:
		t.Fatal("native frame notification missing")
	}
	b, _, e := d.SnapshotSurface(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if allocator.readbacks.Load() != 0 {
		t.Fatal("native path implicitly read back CPU pixels")
	}
	var afd, bfd int
	inspect := func(f frame.SurfaceFrame, invert bool, want byte, fdOut *int) error {
		return f.Surface.Use(ctx, func(desc frame.SurfaceDesc, v any) error {
			h := v.(frame.DMABufHandle)
			if desc.Kind != frame.SurfaceDMABuf || h.YInverted != invert || len(h.Planes) != 1 || h.Modifier != drmModifierLinear {
				return fmt.Errorf("wrong native metadata")
			}
			*fdOut = h.Planes[0].FD
			var pix [4]byte
			if n, e := unix.Pread(*fdOut, pix[:], 0); e != nil || n != 4 || pix[0] != want {
				return fmt.Errorf("native fixture storage changed %v %v", pix, e)
			}
			return nil
		})
	}
	if e = inspect(a, false, 20, &afd); e != nil {
		t.Fatal(e)
	}
	if e = inspect(b, true, 21, &bfd); e != nil {
		t.Fatal(e)
	}
	if afd == bfd || b.Sequence != a.Sequence+1 {
		t.Fatal("native buffer aliased distinct leased frames")
	}
	cpu, _, e := d.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if cpu.Buffer.Row(0, 0, 1)[0] != 71 || cpu.Sequence != b.Sequence {
		t.Fatal("wrong lazy CPU origin/sequence")
	}
	if _, _, e = d.Snapshot(ctx); e != nil || allocator.readbacks.Load() != 1 {
		t.Fatal("CPU snapshot repeated mapping", e)
	}
	n.finish(nil)
	if allocator.released.Load() != 1 || allocator.resources.Load() != 2 {
		t.Fatal("source close invalidated retained resources")
	}
	if e = inspect(a, false, 20, &afd); e != nil {
		t.Fatal(e)
	}
	a.Close()
	b.Close()
	if allocator.resources.Load() != 0 {
		t.Fatal("native resource leak")
	}
	if _, e = unix.FcntlInt(uintptr(afd), unix.F_GETFD, 0); e != unix.EBADF {
		t.Fatalf("borrowed plane not released %v", e)
	}
}
func TestNativeLeaseBackpressureAndStop(t *testing.T) {
	a := &fakeNativeAllocator{}
	n := newNativeState(a, 4, 2)
	n.modifiers[drmARGB8888] = []uint64{drmModifierLinear}
	size := image.Pt(1, 1)
	for i := 0; i < 2; i++ {
		b, e := n.allocate(size, drmARGB8888)
		if e != nil {
			t.Fatal(e)
		}
		if e = n.publish(size, b, 0); e != nil {
			t.Fatal(e)
		}
		f, _, e := n.surface(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
	}
	done := make(chan error, 1)
	go func() { _, e := n.allocate(size, drmARGB8888); done <- e }()
	select {
	case <-done:
		t.Fatal("native pool ignored bounded backpressure")
	case <-time.After(40 * time.Millisecond):
	}
	n.finish(nil)
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("expected stopped allocation")
		}
	case <-time.After(time.Second):
		t.Fatal("native Close did not unblock pending allocation")
	}
}
func TestGBMRejectNonDRMDevice(t *testing.T) {
	if g, e := openGBM("/dev/null"); e == nil {
		g.release()
		t.Fatal("accepted non-DRM device")
	}
}
