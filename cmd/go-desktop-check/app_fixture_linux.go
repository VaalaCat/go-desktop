//go:build linux && !android

package main

import (
	"fmt"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"os"
)

func ownedAppFixture(title, color string) error {
	if color != "red" && color != "green" {
		return fmt.Errorf("invalid fixture color")
	}
	c, e := xgb.NewConn()
	if e != nil {
		return e
	}
	defer c.Close()
	s := xproto.Setup(c).DefaultScreen(c)
	w, e := xproto.NewWindowId(c)
	if e != nil {
		return e
	}
	rgb := uint32(0xe61414)
	if color == "green" {
		rgb = 0x14cc14
	}
	mask := uint32(xproto.CwBackPixel | xproto.CwEventMask)
	events := uint32(xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion | xproto.EventMaskExposure | xproto.EventMaskStructureNotify)
	if e = xproto.CreateWindowChecked(c, s.RootDepth, w, s.Root, 120, 120, 360, 260, 0, xproto.WindowClassInputOutput, s.RootVisual, mask, []uint32{rgb, events}).Check(); e != nil {
		return e
	}
	defer xproto.DestroyWindow(c, w)
	if e = xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w, xproto.AtomWmName, xproto.AtomString, 8, uint32(len(title)), []byte(title)).Check(); e != nil {
		return e
	}
	atom, e := xproto.InternAtom(c, false, uint16(len("_NET_WM_PID")), "_NET_WM_PID").Reply()
	if e == nil {
		pid := make([]byte, 4)
		xgb.Put32(pid, uint32(os.Getpid()))
		_ = xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w, atom.Atom, xproto.AtomCardinal, 32, 1, pid).Check()
	}
	if e = xproto.MapWindowChecked(c, w).Check(); e != nil {
		return e
	}
	_ = xproto.SetInputFocusChecked(c, xproto.InputFocusPointerRoot, w, xproto.TimeCurrentTime).Check()
	fmt.Println("READY")
	for {
		ev, e := c.WaitForEvent()
		if e != nil {
			return e
		}
		switch ev.(type) {
		case xproto.KeyPressEvent:
			fmt.Println("KEY")
		case xproto.ButtonPressEvent:
			fmt.Println("POINTER")
		case xproto.DestroyNotifyEvent:
			return nil
		}
	}
}
func foregroundWitness() (string, bool) {
	c, e := xgb.NewConn()
	if e != nil {
		return "", false
	}
	defer c.Close()
	s := xproto.Setup(c).DefaultScreen(c)
	f, e := xproto.GetInputFocus(c).Reply()
	if e != nil {
		return "", false
	}
	p, e := xproto.QueryPointer(c, s.Root).Reply()
	if e != nil {
		return "", false
	}
	return fmt.Sprintf("%d:%d:%d", f.Focus, p.RootX, p.RootY), true
}
