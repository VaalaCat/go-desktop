//go:build darwin

package accessibility

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	axSuccess              = 0
	axInvalidElement       = -25202
	axAttributeUnsupported = -25205
	axActionUnsupported    = -25206
	axNotImplemented       = -25208
	axAPIDisabled          = -25211
	axNoValue              = -25212
	axUTF8                 = 0x08000100
)

type axLib struct {
	isTrusted           func() bool
	createApplication   func(int32) uintptr
	getPID              func(uintptr, *int32) int32
	setTimeout          func(uintptr, float32) int32
	copyAttribute       func(uintptr, uintptr, *uintptr) int32
	getAttributeCount   func(uintptr, uintptr, *int64) int32
	copyAttributeValues func(uintptr, uintptr, int64, int64, *uintptr) int32
	isSettable          func(uintptr, uintptr, *uint8) int32
	setAttribute        func(uintptr, uintptr, uintptr) int32
	copyActions         func(uintptr, *uintptr) int32
	performAction       func(uintptr, uintptr) int32
	elementType         func() uintptr
	valueType           func() uintptr
	valueGet            func(uintptr, int32, unsafe.Pointer) bool
	cfType              func(uintptr) uintptr
	releaseCF           func(uintptr)
	retainCF            func(uintptr) uintptr
	equalCF             func(uintptr, uintptr) bool
	stringType          func() uintptr
	stringNew           func(uintptr, *byte, int64, uint32, bool) uintptr
	stringCopy          func(uintptr, *byte, int64, uint32) bool
	arrayType           func() uintptr
	arrayCount          func(uintptr) int64
	arrayGet            func(uintptr, int64) uintptr
	boolType            func() uintptr
	boolGet             func(uintptr) bool
	boolTrue            uintptr
	procInfo            func(int32, int32, uint64, unsafe.Pointer, int32) int32
}

var axOnce sync.Once
var axAPI *axLib
var axLoadErr error

func loadAX() (*axLib, error) {
	axOnce.Do(func() {
		a := new(axLib)
		as, e := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			axLoadErr = e
			return
		}
		cf, e := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			axLoadErr = e
			return
		}
		lp, e := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			axLoadErr = e
			return
		}
		// Keep system frameworks loaded for the lifetime of the process.
		for _, f := range []struct {
			h    uintptr
			name string
			dst  any
		}{
			{as, "AXIsProcessTrusted", &a.isTrusted}, {as, "AXUIElementCreateApplication", &a.createApplication},
			{as, "AXUIElementGetPid", &a.getPID}, {as, "AXUIElementSetMessagingTimeout", &a.setTimeout},
			{as, "AXUIElementCopyAttributeValue", &a.copyAttribute}, {as, "AXUIElementGetAttributeValueCount", &a.getAttributeCount},
			{as, "AXUIElementCopyAttributeValues", &a.copyAttributeValues}, {as, "AXUIElementIsAttributeSettable", &a.isSettable},
			{as, "AXUIElementSetAttributeValue", &a.setAttribute}, {as, "AXUIElementCopyActionNames", &a.copyActions},
			{as, "AXUIElementPerformAction", &a.performAction}, {as, "AXUIElementGetTypeID", &a.elementType},
			{as, "AXValueGetTypeID", &a.valueType}, {as, "AXValueGetValue", &a.valueGet},
			{cf, "CFGetTypeID", &a.cfType}, {cf, "CFRelease", &a.releaseCF}, {cf, "CFRetain", &a.retainCF}, {cf, "CFEqual", &a.equalCF},
			{cf, "CFStringGetTypeID", &a.stringType}, {cf, "CFStringCreateWithBytes", &a.stringNew}, {cf, "CFStringGetCString", &a.stringCopy},
			{cf, "CFArrayGetTypeID", &a.arrayType}, {cf, "CFArrayGetCount", &a.arrayCount}, {cf, "CFArrayGetValueAtIndex", &a.arrayGet},
			{cf, "CFBooleanGetTypeID", &a.boolType}, {cf, "CFBooleanGetValue", &a.boolGet},
			{lp, "proc_pidinfo", &a.procInfo},
		} {
			sym, e := purego.Dlsym(f.h, f.name)
			if e != nil {
				axLoadErr = fmt.Errorf("accessibility: %s: %w", f.name, e)
				return
			}
			purego.RegisterFunc(f.dst, sym)
		}
		v, e := purego.Dlsym(cf, "kCFBooleanTrue")
		if e != nil {
			axLoadErr = e
			return
		}
		a.boolTrue = *(*uintptr)(unsafe.Pointer(v))
		if a.boolTrue == 0 {
			axLoadErr = ErrUnsupported
			return
		}
		axAPI = a
	})
	return axAPI, axLoadErr
}
func openAX(ctx context.Context, o AXOptions) (Session, error) {
	n, e := loadAX()
	if e != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, e)
	}
	return newAXSession(ctx, o, n)
}
func (a *axLib) trusted() bool           { return a.isTrusted() }
func (a *axLib) root(pid int32) axObject { return axObject(a.createApplication(pid)) }
func (a *axLib) release(o axObject) {
	if o != 0 {
		a.releaseCF(uintptr(o))
	}
}
func (a *axLib) equal(x, y axObject) bool { return a.equalCF(uintptr(x), uintptr(y)) }

// struct proc_bsdinfo, from <sys/proc_info.h> (Darwin LP64). Process
// start timestamps distinguish reuse of the scoped numeric PID.
type axProcBSDInfo struct {
	flags, status, xstatus, pid, ppid, uid, gid, ruid, rgid, svuid, svgid, rfu1 uint32
	comm                                                                        [16]byte
	name                                                                        [32]byte
	nfiles, pgid, pjobc, eTdev, eTpgid                                          uint32
	nice                                                                        int32
	startSec, startUsec                                                         uint64
}

func (a *axLib) identity(pid int32) (axIdentity, error) {
	var info axProcBSDInfo
	size := int32(unsafe.Sizeof(info))
	if got := a.procInfo(pid, 3, 0, unsafe.Pointer(&info), size); got != size || info.pid != uint32(pid) || info.startSec == 0 {
		return axIdentity{}, ErrStaleElement
	}
	return axIdentity{info.startSec, info.startUsec}, nil
}
func axError(code int32) error {
	switch code {
	case axSuccess:
		return nil
	case axInvalidElement:
		return ErrStaleElement
	case axAPIDisabled:
		return ErrPermission
	case axAttributeUnsupported, axNoValue:
		return errAXNoAttribute
	case axActionUnsupported, axNotImplemented:
		return ErrUnsupported
	default:
		return fmt.Errorf("%w: AXError %d", ErrRejected, code)
	}
}
func (a *axLib) pid(ctx context.Context, o axObject) (int32, error) {
	if e := ctx.Err(); e != nil {
		return 0, e
	}
	if o == 0 || a.cfType(uintptr(o)) != a.elementType() {
		return 0, ErrStaleElement
	}
	var pid int32
	e := axError(a.getPID(uintptr(o), &pid))
	return pid, e
}
func (a *axLib) prepare(ctx context.Context, o axObject) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	timeout := 250 * time.Millisecond
	if d, ok := ctx.Deadline(); ok && time.Until(d) < timeout {
		timeout = time.Until(d)
	}
	if timeout <= 0 {
		return context.DeadlineExceeded
	}
	// AX IPC is synchronous. Limit each call to its remaining operation
	// budget, no goroutine serializing an abandoned native call.
	return axError(a.setTimeout(uintptr(o), float32(timeout.Seconds())))
}
func (a *axLib) makeString(s string) uintptr {
	b := []byte(s)
	if len(b) == 0 {
		return a.stringNew(0, nil, 0, axUTF8, false)
	}
	return a.stringNew(0, &b[0], int64(len(b)), axUTF8, false)
}
func (a *axLib) string(v uintptr) (string, error) {
	if v == 0 || a.cfType(v) != a.stringType() {
		return "", ErrRejected
	}
	buf := make([]byte, 16385)
	if !a.stringCopy(v, &buf[0], int64(len(buf)), axUTF8) {
		return "", ErrLimit
	}
	end := bytes.IndexByte(buf, 0)
	if end < 0 {
		return "", ErrLimit
	}
	return string(buf[:end]), nil
}
func (a *axLib) attribute(ctx context.Context, o axObject, name string) (uintptr, error) {
	if e := a.prepare(ctx, o); e != nil {
		return 0, e
	}
	key := a.makeString(name)
	if key == 0 {
		return 0, ErrRejected
	}
	defer a.releaseCF(key)
	var v uintptr
	if e := axError(a.copyAttribute(uintptr(o), key, &v)); e != nil {
		if v != 0 {
			a.releaseCF(v)
		}
		return 0, e
	}
	if v == 0 {
		return 0, errAXNoAttribute
	}
	return v, nil
}
func (a *axLib) textAttr(ctx context.Context, o axObject, name string) (string, error) {
	v, e := a.attribute(ctx, o, name)
	if e != nil {
		return "", e
	}
	defer a.releaseCF(v)
	return a.string(v)
}
func (a *axLib) boolAttr(ctx context.Context, o axObject, name string) (bool, error) {
	v, e := a.attribute(ctx, o, name)
	if e != nil {
		return false, e
	}
	defer a.releaseCF(v)
	if a.cfType(v) != a.boolType() {
		return false, ErrRejected
	}
	return a.boolGet(v), nil
}
func (a *axLib) geometry(ctx context.Context, o axObject, name string, kind int32) ([2]float64, error) {
	var v [2]float64
	x, e := a.attribute(ctx, o, name)
	if e != nil {
		return v, e
	}
	defer a.releaseCF(x)
	if a.cfType(x) != a.valueType() || !a.valueGet(x, kind, unsafe.Pointer(&v)) {
		return v, ErrRejected
	}
	if math.IsNaN(v[0]) || math.IsNaN(v[1]) || math.IsInf(v[0], 0) || math.IsInf(v[1], 0) || v[0] < math.MinInt32 || v[1] < math.MinInt32 || v[0] > math.MaxInt32 || v[1] > math.MaxInt32 {
		return v, ErrLimit
	}
	return v, nil
}
func (a *axLib) settable(ctx context.Context, o axObject, name string) bool {
	if a.prepare(ctx, o) != nil {
		return false
	}
	key := a.makeString(name)
	if key == 0 {
		return false
	}
	defer a.releaseCF(key)
	var v uint8
	return a.isSettable(uintptr(o), key, &v) == 0 && v != 0
}
func (a *axLib) count(ctx context.Context, o axObject) (int, error) {
	if e := a.prepare(ctx, o); e != nil {
		return 0, e
	}
	key := a.makeString("AXChildren")
	if key == 0 {
		return 0, ErrRejected
	}
	defer a.releaseCF(key)
	var n int64
	e := axError(a.getAttributeCount(uintptr(o), key, &n))
	if errors.Is(e, errAXNoAttribute) {
		return 0, nil
	}
	if e != nil {
		return 0, e
	}
	if n < 0 || n > math.MaxInt32 {
		return 0, ErrLimit
	}
	return int(n), nil
}
func (a *axLib) children(ctx context.Context, o axObject, max int) ([]axObject, error) {
	if max <= 0 {
		return nil, nil
	}
	if e := a.prepare(ctx, o); e != nil {
		return nil, e
	}
	key := a.makeString("AXChildren")
	if key == 0 {
		return nil, ErrRejected
	}
	defer a.releaseCF(key)
	var arr uintptr
	e := axError(a.copyAttributeValues(uintptr(o), key, 0, int64(max), &arr))
	if arr != 0 {
		defer a.releaseCF(arr)
	}
	if e != nil {
		return nil, e
	}
	if arr == 0 || a.cfType(arr) != a.arrayType() {
		return nil, ErrRejected
	}
	count := a.arrayCount(arr)
	if count < 0 || count > int64(max) {
		return nil, ErrLimit
	}
	result := make([]axObject, 0, count)
	for i := int64(0); i < count; i++ {
		v := a.arrayGet(arr, i)
		if v != 0 && a.cfType(v) == a.elementType() {
			result = append(result, axObject(a.retainCF(v)))
		}
	}
	return result, nil
}
func (a *axLib) parent(ctx context.Context, o axObject) (axObject, error) {
	v, e := a.attribute(ctx, o, "AXParent")
	if e != nil {
		return 0, e
	}
	if a.cfType(v) != a.elementType() {
		a.releaseCF(v)
		return 0, ErrStaleElement
	}
	return axObject(v), nil
}
func (a *axLib) invokes(ctx context.Context, o axObject) ([]ActionDescriptor, error) {
	if e := a.prepare(ctx, o); e != nil {
		return nil, e
	}
	var arr uintptr
	e := axError(a.copyActions(uintptr(o), &arr))
	if arr != 0 {
		defer a.releaseCF(arr)
	}
	if e != nil {
		return nil, e
	}
	if arr == 0 || a.cfType(arr) != a.arrayType() {
		return nil, ErrRejected
	}
	n := a.arrayCount(arr)
	if n < 0 || n > 32 {
		return nil, ErrLimit
	}
	list := make([]ActionDescriptor, 0, n)
	for i := int64(0); i < n; i++ {
		name, err := a.string(a.arrayGet(arr, i))
		if err != nil {
			return nil, err
		}
		if name != "" && len(name) <= 1024 {
			list = append(list, ActionDescriptor{Kind: Invoke, Name: name})
		}
	}
	return list, nil
}
func (a *axLib) read(ctx context.Context, o axObject, actions bool) (Element, error) {
	var node Element
	role, e := a.textAttr(ctx, o, "AXRole")
	if e != nil {
		return node, e
	}
	node.Role = role
	sub, e := a.textAttr(ctx, o, "AXSubrole")
	// Unknown errors reading protection classification must not expose a name
	// or allow an action. Unsupported/no-value is a standard absent subrole.
	if e != nil && !errors.Is(e, errAXNoAttribute) {
		return node, e
	}
	node.State.Protected = axProtected(role, sub)
	if !node.State.Protected {
		node.Name, e = a.textAttr(ctx, o, "AXTitle")
		if e != nil && !errors.Is(e, errAXNoAttribute) {
			return node, e
		}
	}
	node.State.Enabled, _ = a.boolAttr(ctx, o, "AXEnabled")
	node.State.Focused, _ = a.boolAttr(ctx, o, "AXFocused")
	hidden, _ := a.boolAttr(ctx, o, "AXHidden")
	minimized, _ := a.boolAttr(ctx, o, "AXMinimized")
	if !hidden && !minimized {
		p, pe := a.geometry(ctx, o, "AXPosition", 1)
		s, se := a.geometry(ctx, o, "AXSize", 2)
		if pe == nil && se == nil && s[0] >= 1 && s[1] >= 1 {
			node.Bounds = &Bounds{X: int32(p[0]), Y: int32(p[1]), Width: int32(s[0]), Height: int32(s[1])}
			// Geometry suggests presentation, but AX has no universal
			// occlusion/visibility API; never assert actually showing.
			node.State.Visible = true
		}
	}
	if !node.State.Protected {
		node.State.Focusable = a.settable(ctx, o, "AXFocused")
		node.State.Editable = (role == "AXTextField" || role == "AXTextArea") && a.settable(ctx, o, "AXValue")
	}
	node.ChildCount, e = a.count(ctx, o)
	if e != nil {
		return node, e
	}
	if actions && !node.State.Protected && node.State.Enabled && !hidden && !minimized {
		node.Actions, _ = a.invokes(ctx, o)
		if node.State.Focusable {
			node.Actions = append(node.Actions, ActionDescriptor{Kind: Focus})
		}
		if node.State.Editable {
			node.Actions = append(node.Actions, ActionDescriptor{Kind: SetText})
		}
	}
	return node, ctx.Err()
}
func (a *axLib) action(ctx context.Context, o axObject, act Action) error {
	if e := a.prepare(ctx, o); e != nil {
		return e
	}
	var key, v uintptr
	switch act.Kind {
	case Invoke:
		key = a.makeString(act.Name)
		if key == 0 {
			return ErrRejected
		}
		defer a.releaseCF(key)
		return axError(a.performAction(uintptr(o), key))
	case Focus:
		key = a.makeString("AXFocused")
		v = a.boolTrue
	case SetText:
		key = a.makeString("AXValue")
		v = a.makeString(act.Text)
		if v != 0 {
			defer a.releaseCF(v)
		}
	default:
		return ErrRejected
	}
	if key != 0 {
		defer a.releaseCF(key)
	}
	if key == 0 || v == 0 {
		return ErrRejected
	}
	return axError(a.setAttribute(uintptr(o), key, v))
}
