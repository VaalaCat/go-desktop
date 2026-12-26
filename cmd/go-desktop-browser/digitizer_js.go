//go:build js && wasm

package main

import (
	"context"
	"encoding/json"
	"runtime"
	"strconv"
	"syscall/js"

	"github.com/VaalaCat/go-desktop/desktop"
	native "github.com/VaalaCat/go-desktop/protocol/session"
)

// Digitizer metadata is JSON, using quoted generations to avoid truncating
// uint64 in JS. The async geometry request leaves the transport pump running.
// Touch/pen go through the same bounded ordered queue as ordinary inputs.
func bindDigitizerNative(obj js.Value) {
	bindDisplayOperation(obj, "nativeDigitizer", 2, func(s *nativeBrowserSession, a []js.Value) (any, error) {
		if a[1].Type() != js.TypeString {
			return nil, errDisplayArguments
		}
		seq, e := strconv.ParseUint(a[1].String(), 10, 64)
		if e != nil || seq == 0 {
			return nil, errDisplayArguments
		}
		info, e := s.Digitizer(context.Background(), seq)
		if e != nil {
			return nil, e
		}
		b, e := json.Marshal(info)
		if e != nil {
			return nil, e
		}
		return js.Global().Get("JSON").Call("parse", string(b)), nil
	})
	bind(obj, "sendTouchFrame", 2, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || a[1].Type() != js.TypeString {
			return -1
		}
		data := a[1].String()
		if len(data) > native.MaxControlBytes {
			return -1
		}
		var f desktop.TouchFrame
		if e := json.Unmarshal([]byte(data), &f); e != nil {
			return -1
		}
		if e := s.SendTouch(f); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
	bind(obj, "sendPenEvent", 2, func(a []js.Value) any {
		s, ok := nativeGet(a)
		if !ok || a[1].Type() != js.TypeString {
			return -1
		}
		data := a[1].String()
		if len(data) > native.MaxControlBytes {
			return -1
		}
		var p desktop.PenEvent
		if e := json.Unmarshal([]byte(data), &p); e != nil {
			return -1
		}
		if e := s.SendPen(p); e != nil {
			return inputResult(e)
		}
		runtime.Gosched()
		return 0
	})
}
