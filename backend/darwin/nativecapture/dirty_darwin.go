//go:build darwin && !ios

package nativecapture

import (
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// The attachment keys are public ScreenCaptureKit constants. Resolve only
// for the explicit trusted-dirty mode; failure is a full-frame fallback.
type attachmentAPI struct {
	attachments               func(uintptr, bool) uintptr
	arrayCount                func(uintptr) int
	arrayAt                   func(uintptr, int) uintptr
	dictValue                 func(uintptr, uintptr) uintptr
	typeID                    func(uintptr) uintptr
	arrayID, dictID, numberID func() uintptr
	number                    func(uintptr, int, *int64) bool
	rectDict                  func(uintptr, *dirtyRect) bool
	statusKey, rectsKey       uintptr
}

var attachmentLoad struct {
	once sync.Once
	a    attachmentAPI
	ok   bool
}

func loadAttachments() (*attachmentAPI, bool) {
	attachmentLoad.once.Do(func() { attachmentLoad.ok = loadAttachmentAPI(&attachmentLoad.a) })
	return &attachmentLoad.a, attachmentLoad.ok
}
func loadAttachmentAPI(a *attachmentAPI) (ok bool) {
	// A missing framework, symbol, or binding leaves dirty rectangles
	// unavailable; it must not affect the default full-copy path.
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	var handles []uintptr
	defer func() {
		if !ok {
			for _, h := range handles {
				_ = purego.Dlclose(h)
			}
		}
	}()
	open := func(name string) (uintptr, bool) {
		h, e := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if e != nil {
			return 0, false
		}
		handles = append(handles, h)
		return h, true
	}
	cm, b := open("CoreMedia")
	if !b {
		return false
	}
	cf, b := open("CoreFoundation")
	if !b {
		return false
	}
	cg, b := open("CoreGraphics")
	if !b {
		return false
	}
	sc, b := open("ScreenCaptureKit")
	if !b {
		return false
	}
	for _, binding := range []struct {
		h uintptr
		s string
		d any
	}{
		{cm, "CMSampleBufferGetSampleAttachmentsArray", &a.attachments},
		{cf, "CFArrayGetCount", &a.arrayCount}, {cf, "CFArrayGetValueAtIndex", &a.arrayAt},
		{cf, "CFDictionaryGetValue", &a.dictValue}, {cf, "CFGetTypeID", &a.typeID},
		{cf, "CFArrayGetTypeID", &a.arrayID}, {cf, "CFDictionaryGetTypeID", &a.dictID},
		{cf, "CFNumberGetTypeID", &a.numberID}, {cf, "CFNumberGetValue", &a.number},
		{cg, "CGRectMakeWithDictionaryRepresentation", &a.rectDict},
	} {
		p, e := purego.Dlsym(binding.h, binding.s)
		if e != nil {
			return false
		}
		purego.RegisterFunc(binding.d, p)
	}
	for _, binding := range []struct {
		name string
		dest *uintptr
	}{
		{"SCStreamFrameInfoStatus", &a.statusKey}, {"SCStreamFrameInfoDirtyRects", &a.rectsKey},
	} {
		p, e := purego.Dlsym(sc, binding.name)
		if e != nil || p == 0 {
			return false
		}
		*binding.dest = *(*uintptr)(unsafe.Pointer(p))
		if *binding.dest == 0 {
			return false
		}
	}
	return true
}

// sampleDirtyRects accepts only the complete-frame status and an entire array
// of validated CGRect dictionaries. All objects are borrowed from the sample
// and accessed only synchronously in that sample's callback.
func sampleDirtyRects(sample uintptr) ([]dirtyRect, bool) {
	a, ok := loadAttachments()
	if !ok {
		return nil, false
	}
	atts := a.attachments(sample, false)
	if atts == 0 || a.typeID(atts) != a.arrayID() || a.arrayCount(atts) < 1 {
		return nil, false
	}
	dict := a.arrayAt(atts, 0)
	if dict == 0 || a.typeID(dict) != a.dictID() {
		return nil, false
	}
	status := a.dictValue(dict, a.statusKey)
	if status == 0 || a.typeID(status) != a.numberID() {
		return nil, false
	}
	var code int64
	if !a.number(status, 4, &code) || code != 0 {
		return nil, false
	} // kCFNumberSInt64Type; SCFrameStatusComplete
	rects := a.dictValue(dict, a.rectsKey)
	if rects == 0 || a.typeID(rects) != a.arrayID() {
		return nil, false
	}
	n := a.arrayCount(rects)
	if n <= 0 || n > maxDirtyRects {
		return nil, false
	}
	out := make([]dirtyRect, n)
	for i := range out {
		d := a.arrayAt(rects, i)
		if d == 0 || a.typeID(d) != a.dictID() || !a.rectDict(d, &out[i]) {
			return nil, false
		}
	}
	return out, true
}
