//go:build !android && !ios

// Portable input translation for native adapters. Tests use a recording
// driver; only explicitly selected platform drivers send actual input.
package control

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/aiwaki/makc"

	"github.com/VaalaCat/go-desktop/desktop"
)

type Driver interface {
	PressKey(context.Context, makc.Key) error
	ReleaseKey(context.Context, makc.Key) error
	Text(context.Context, string) error
	Move(context.Context, image.Point) error
	PressButton(context.Context, makc.MouseButton) error
	ReleaseButton(context.Context, makc.MouseButton) error
	Wheel(context.Context, int) error
	HWheel(context.Context, int) error
}
type Controller struct {
	mu           sync.Mutex
	closed       bool
	driver       Driver
	layout       func() (Geometry, error)
	initial      Geometry
	size         image.Point
	held         map[uint32]makc.Key
	physicalHeld map[desktop.KeyUsage]bool
	buttons      uint8
	wheels       uint8
}

func NewController(d Driver, size image.Point, initial Geometry, layout func() (Geometry, error)) *Controller {
	return &Controller{driver: d, size: size, initial: initial, layout: layout, held: make(map[uint32]makc.Key), physicalHeld: make(map[desktop.KeyUsage]bool)}
}

var specialKeys = map[uint32]makc.Key{
	0xff08: makc.KeyBackspace, 0xff09: makc.KeyTab, 0xff0d: makc.KeyEnter, 0xff1b: makc.KeyEscape,
	0xffff: makc.KeyDelete, 0xff50: makc.KeyHome, 0xff51: makc.KeyLeft, 0xff52: makc.KeyUp,
	0xff53: makc.KeyRight, 0xff54: makc.KeyDown, 0xff55: makc.KeyPageUp, 0xff56: makc.KeyPageDown, 0xff57: makc.KeyEnd,
	0xff6a: makc.KeyHelp, 0xff8d: makc.KeyEnter, 0xffab: makc.KeyAdd, 0xffaa: makc.KeyMultiply, 0xffad: makc.KeySubtract,
	0xffae: makc.KeyDecimal, 0xffaf: makc.KeyDivide,
	0xffe1: makc.KeyLeftShift, 0xffe2: makc.KeyRightShift, 0xffe3: makc.KeyLeftControl, 0xffe4: makc.KeyRightControl,
	0xffe5: makc.KeyCapsLock, 0xffe7: makc.KeyLeftWindows, 0xffe8: makc.KeyRightWindows, 0xffe9: makc.KeyLeftAlt, 0xffea: makc.KeyRightAlt,
	0xffeb: makc.KeyLeftWindows, 0xffec: makc.KeyRightWindows,
}

type keyTranslation struct {
	Key   makc.Key
	Text  rune
	Shift bool
}

var punctuation = map[rune]makc.Key{
	' ': makc.KeySpace, ';': makc.KeySemicolon, '=': makc.KeyEquals, ',': makc.KeyComma, '-': makc.KeyMinus, '.': makc.KeyDot, '/': makc.KeySlash,
	0x60: makc.KeyBackQuote, '[': makc.KeyLeftSquareBracket, ']': makc.KeyRightSquareBracket, 0x5c: makc.KeyBackslash, 0x27: makc.KeySingleQuote,
}
var shifted = map[rune]rune{'!': '1', '@': '2', '#': '3', '$': '4', '%': '5', '^': '6', '&': '7', '*': '8', '(': '9', ')': '0', '_': '-', '+': '=', '{': '[', '}': ']', '|': 0x5c, ':': ';', '"': 0x27, '<': ',', '>': '.', '?': '/', '~': 0x60}

func physical(r rune) makc.Key {
	if r >= 'a' && r <= 'z' {
		return makc.KeyA + makc.Key(r-'a')
	}
	if r >= 'A' && r <= 'Z' {
		return makc.KeyA + makc.Key(r-'A')
	}
	if r >= '0' && r <= '9' {
		return makc.Key0 + makc.Key(r-'0')
	}
	return punctuation[r]
}
func translate(k uint32) keyTranslation {
	if v, ok := specialKeys[k]; ok {
		return keyTranslation{Key: v}
	}
	if k >= 0xffbe && k <= 0xffc9 {
		return keyTranslation{Key: makc.KeyF1 + makc.Key(k-0xffbe)}
	}
	if k >= 0xffb0 && k <= 0xffb9 {
		return keyTranslation{Key: makc.KeyNumpad0 + makc.Key(k-0xffb0)}
	}
	var r rune
	if k >= 0x20 && k <= 0xff {
		r = rune(k)
	} else if k&0xff000000 == 0x01000000 {
		r = rune(k & 0x00ffffff)
	}
	if !unicode.IsPrint(r) {
		return keyTranslation{}
	}
	if base, ok := shifted[r]; ok {
		return keyTranslation{Key: physical(base), Text: r, Shift: true}
	}
	return keyTranslation{Key: physical(r), Text: r, Shift: r >= 'A' && r <= 'Z'}
}
func (c *Controller) shiftHeld() bool {
	if c.physicalHeld[desktop.KeyUsageLeftShift] || c.physicalHeld[desktop.KeyUsageRightShift] {
		return true
	}
	for _, k := range c.held {
		if k == makc.KeyLeftShift || k == makc.KeyRightShift {
			return true
		}
	}
	return false
}
func (c *Controller) shortcutHeld() bool {
	for _, u := range []desktop.KeyUsage{desktop.KeyUsageLeftControl, desktop.KeyUsageRightControl, desktop.KeyUsageLeftAlt, desktop.KeyUsageRightAlt, desktop.KeyUsageLeftGUI, desktop.KeyUsageRightGUI} {
		if c.physicalHeld[u] {
			return true
		}
	}
	for _, k := range c.held {
		switch k {
		case makc.KeyLeftControl, makc.KeyRightControl, makc.KeyLeftAlt, makc.KeyRightAlt, makc.KeyLeftWindows, makc.KeyRightWindows:
			return true
		}
	}
	return false
}
func (c *Controller) key(ctx context.Context, e desktop.Event) error {
	if k, ok := c.held[e.Keysym]; ok {
		if e.Down {
			return c.driver.PressKey(ctx, k)
		}
		for sym, key := range c.held {
			if sym != e.Keysym && key == k {
				delete(c.held, e.Keysym)
				return nil
			}
		}
		if err := c.driver.ReleaseKey(ctx, k); err != nil {
			return err
		}
		delete(c.held, e.Keysym)
		return nil
	}
	if !e.Down {
		return nil
	}
	// Mac/Win logical virtual-key and raw physical scancodes can alias
	// on the active layout; don't release a key owned by the other API.
	if len(c.physicalHeld) != 0 {
		return desktop.ErrControlBusy
	}
	t := translate(e.Keysym)
	// RFB keysyms carry character semantics while CGEvent key codes are
	// physical. For Unicode and uppercase/punctuation without explicit
	// Shift, inject text only when no shortcut modifiers are held. Text
	// injection is not physical key-down/up and is documented as such.
	if t.Text != 0 && !c.shortcutHeld() && (t.Key == 0 || (t.Shift && !c.shiftHeld())) {
		return c.driver.Text(ctx, string(t.Text))
	}
	if t.Key == 0 {
		return desktop.ErrUnsupportedInput
	}
	if err := c.driver.PressKey(ctx, t.Key); err != nil {
		return err
	}
	c.held[e.Keysym] = t.Key
	return nil
}

var pointerButtons = []struct {
	bit uint8
	key makc.MouseButton
}{{1, makc.ButtonLeft}, {2, makc.ButtonMiddle}, {4, makc.ButtonRight}}

func (c *Controller) releaseButtons(ctx context.Context) error {
	var errs []error
	for _, b := range pointerButtons {
		if c.buttons&b.bit != 0 {
			if e := c.driver.ReleaseButton(ctx, b.key); e != nil {
				errs = append(errs, e)
			} else {
				c.buttons &^= b.bit
			}
		}
	}
	c.wheels = 0
	return errors.Join(errs...)
}
func (c *Controller) mapPosition(ctx context.Context, position image.Point) (image.Point, error) {
	g, err := c.layout()
	if err != nil || !g.Valid() || math.Abs(g.Rotation) > 0.001 || math.Abs(g.W-c.initial.W) > 0.01 || math.Abs(g.H-c.initial.H) > 0.01 {
		if err == nil {
			err = fmt.Errorf("desktop control: display Geometry changed; reopen capture before injecting input")
		}
		return image.Point{}, errors.Join(err, c.releaseButtons(ctx))
	}
	return mapPoint(position, c.size, g)
}
func (c *Controller) pointer(ctx context.Context, e desktop.Event) error {
	p, err := c.mapPosition(ctx, e.Position)
	if err != nil {
		return err
	}
	if err = c.driver.Move(ctx, p); err != nil {
		return err
	}
	for _, b := range pointerButtons {
		old, want := c.buttons&b.bit != 0, e.Buttons&b.bit != 0
		if old == want {
			continue
		}
		if want {
			err = c.driver.PressButton(ctx, b.key)
		} else {
			err = c.driver.ReleaseButton(ctx, b.key)
		}
		if err != nil {
			return err
		}
		if want {
			c.buttons |= b.bit
		} else {
			c.buttons &^= b.bit
		}
	}
	// RFB wheel bits are pulses (press then release); edge triggering avoids
	// repeated scrolls on otherwise identical pointer movement messages.
	edges := (e.Buttons & 0x78) &^ c.wheels
	for _, w := range []struct {
		bit        uint8
		amount     int
		horizontal bool
	}{{8, 1, false}, {16, -1, false}, {32, -1, true}, {64, 1, true}} {
		if edges&w.bit != 0 {
			if w.horizontal {
				err = c.driver.HWheel(ctx, w.amount)
			} else {
				err = c.driver.Wheel(ctx, w.amount)
			}
			if err != nil {
				return err
			}
		}
	}
	c.wheels = e.Buttons & 0x78
	return nil
}
func (c *Controller) Input(ctx context.Context, e desktop.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("desktop control: input Controller closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch e.Kind {
	case desktop.Key:
		return c.key(ctx, e)
	case desktop.Pointer:
		return c.pointer(ctx, e)
	case desktop.Scroll:
		return c.scroll(ctx, e)
	default:
		return desktop.ErrUnsupportedInput
	}
}
func (c *Controller) ResetInput(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	return c.resetLocked(ctx)
}
func (c *Controller) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.resetLocked(ctx)
}
func (c *Controller) resetLocked(ctx context.Context) error {
	var errs []error
	for sym, k := range c.held {
		if _, live := c.held[sym]; !live {
			continue
		}
		if e := c.driver.ReleaseKey(ctx, k); e != nil {
			errs = append(errs, e)
		} else {
			for other, key := range c.held {
				if key == k {
					delete(c.held, other)
				}
			}
		}
	}
	if d, ok := c.driver.(physicalDriver); ok {
		for u := range c.physicalHeld {
			if e := d.Physical(ctx, u, false); e != nil {
				errs = append(errs, e)
			} else {
				delete(c.physicalHeld, u)
			}
		}
	}
	errs = append(errs, c.releaseButtons(ctx))
	return errors.Join(errs...)
}

// Native physical keyboard path uses USB keyboard usages, not text keysyms.
// The underlying MAKC driver maps these portable named physical keys to
// platform injection. Unmapped usages are rejected, not guessed.
func usageKey(u desktop.KeyUsage) makc.Key {
	switch {
	case u >= 0x04 && u <= 0x1d:
		return makc.KeyA + makc.Key(u-0x04)
	case u >= 0x1e && u <= 0x26:
		return makc.Key1 + makc.Key(u-0x1e)
	case u == 0x27:
		return makc.Key0
	case u >= 0x3a && u <= 0x45:
		return makc.KeyF1 + makc.Key(u-0x3a)
	}
	return usageKeys[u]
}

var usageKeys = map[desktop.KeyUsage]makc.Key{0x28: makc.KeyEnter, 0x29: makc.KeyEscape, 0x2a: makc.KeyBackspace, 0x2b: makc.KeyTab, 0x2c: makc.KeySpace, 0x2d: makc.KeyMinus, 0x2e: makc.KeyEquals, 0x2f: makc.KeyLeftSquareBracket, 0x30: makc.KeyRightSquareBracket, 0x31: makc.KeyBackslash, 0x33: makc.KeySemicolon, 0x34: makc.KeySingleQuote, 0x35: makc.KeyBackQuote, 0x36: makc.KeyComma, 0x37: makc.KeyDot, 0x38: makc.KeySlash, 0x39: makc.KeyCapsLock, 0x4a: makc.KeyHome, 0x4b: makc.KeyPageUp, 0x4c: makc.KeyDelete, 0x4d: makc.KeyEnd, 0x4e: makc.KeyPageDown, 0x4f: makc.KeyRight, 0x50: makc.KeyLeft, 0x51: makc.KeyDown, 0x52: makc.KeyUp, 0x53: makc.KeyClear, 0x54: makc.KeyDivide, 0x55: makc.KeyMultiply, 0x56: makc.KeySubtract, 0x57: makc.KeyAdd, 0x59: makc.KeyNumpad1, 0x5a: makc.KeyNumpad2, 0x5b: makc.KeyNumpad3, 0x5c: makc.KeyNumpad4, 0x5d: makc.KeyNumpad5, 0x5e: makc.KeyNumpad6, 0x5f: makc.KeyNumpad7, 0x60: makc.KeyNumpad8, 0x61: makc.KeyNumpad9, 0x62: makc.KeyNumpad0, 0x63: makc.KeyDecimal, 0xe0: makc.KeyLeftControl, 0xe1: makc.KeyLeftShift, 0xe2: makc.KeyLeftAlt, 0xe3: makc.KeyLeftWindows, 0xe4: makc.KeyRightControl, 0xe5: makc.KeyRightShift, 0xe6: makc.KeyRightAlt, 0xe7: makc.KeyRightWindows}

type physicalDriver interface {
	Physical(context.Context, desktop.KeyUsage, bool) error
}

func (c *Controller) KeyPhysical(ctx context.Context, u desktop.KeyUsage, down bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("desktop control: closed")
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	d, ok := c.driver.(physicalDriver)
	if !ok {
		return desktop.ErrUnsupportedInput
	}
	if c.physicalHeld[u] == down {
		return nil
	}
	if down && len(c.held) != 0 {
		return desktop.ErrControlBusy
	}
	if e := d.Physical(ctx, u, down); e != nil {
		return e
	}
	if down {
		c.physicalHeld[u] = true
	} else {
		delete(c.physicalHeld, u)
	}
	return nil
}
func (c *Controller) TypeText(ctx context.Context, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("desktop control: closed")
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if !utf8.ValidString(text) || len(text) > 65536 {
		return fmt.Errorf("desktop control: invalid or oversized UTF-8 text")
	}
	if len(c.held) != 0 || len(c.physicalHeld) != 0 {
		return desktop.ErrControlBusy
	}
	if text == "" {
		return nil
	}
	return c.driver.Text(ctx, text)
}

type scrollDriver interface {
	desktop.ScrollDevice
	PreciseScroll(context.Context, desktop.Event) error
}

func (c *Controller) ScrollCapabilities() desktop.ScrollUnit {
	return desktop.ScrollCapabilities(c.driver)
}

func (c *Controller) scroll(ctx context.Context, e desktop.Event) error {
	if err := e.ValidateScroll(); err != nil {
		return err
	}
	d, ok := c.driver.(scrollDriver)
	if !ok || !d.ScrollCapabilities().Has(e.ScrollUnit) {
		return desktop.ErrUnsupportedInput
	}
	p, err := c.mapPosition(ctx, e.Position)
	if err != nil {
		return err
	}
	if e.ScrollX != 0 || e.ScrollY != 0 {
		if err := c.driver.Move(ctx, p); err != nil {
			return err
		}
	}
	e.Position = p
	return d.PreciseScroll(ctx, e)
}
