package desktop

import "context"

// KeyUsage is a USB HID Keyboard/Keypad usage (page 0x07), not a character,
// OS virtual-key code, X11 keysym or RDP scancode. Device-specific keys may
// be unsupported; callers must check capabilities and returned errors.
type KeyUsage uint16

const (
	KeyUsageA            KeyUsage = 0x04
	KeyUsageZ            KeyUsage = 0x1d
	KeyUsage1            KeyUsage = 0x1e
	KeyUsage0            KeyUsage = 0x27
	KeyUsageEnter        KeyUsage = 0x28
	KeyUsageEscape       KeyUsage = 0x29
	KeyUsageBackspace    KeyUsage = 0x2a
	KeyUsageTab          KeyUsage = 0x2b
	KeyUsageSpace        KeyUsage = 0x2c
	KeyUsageF1           KeyUsage = 0x3a
	KeyUsageF12          KeyUsage = 0x45
	KeyUsageLeftControl  KeyUsage = 0xe0
	KeyUsageLeftShift    KeyUsage = 0xe1
	KeyUsageLeftAlt      KeyUsage = 0xe2
	KeyUsageLeftGUI      KeyUsage = 0xe3
	KeyUsageRightControl KeyUsage = 0xe4
	KeyUsageRightShift   KeyUsage = 0xe5
	KeyUsageRightAlt     KeyUsage = 0xe6
	KeyUsageRightGUI     KeyUsage = 0xe7
)

// PhysicalKeySink is optional and intentionally separate from protocol
// keysyms. Do not synthesize character semantics by guessing keyboard layout.
type PhysicalKeySink interface {
	KeyPhysical(context.Context, KeyUsage, bool) error
}

// TextSink types UTF-8 via native text injection; it must never use an
// invisible clipboard fallback. Return ErrUnsupportedInput if not possible.
type TextSink interface {
	TypeText(context.Context, string) error
}
