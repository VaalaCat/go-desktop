# Native keyboard and text input

Enable `godesktop.WithInput()` before checking the opened session's
`PhysicalKeys` and `TextInput` capabilities. A capability means the backend
has an input path, not that a focused application accepts every event.

- `desktop.PhysicalKeySink.KeyPhysical(ctx, usage, down)` takes a USB HID
  keyboard usage (page 7). Use it for physical keys and shortcuts, not text.
- `desktop.TextSink.TypeText(ctx, text)` takes UTF-8 text up to 65,536 bytes.
  The Linux key-event paths reject invalid UTF-8 and control characters;
  send Enter or Tab separately as key events. No platform silently pastes
  through the clipboard or uses a toolkit-specific IME shortcut.
- Traditional RFB keysyms describe symbols, not physical HID keys. Use one
  key API consistently for a press and its release. Releasing control or
  closing a source resets its own synthetic input, not the user's keys.
- Text delivery is not atomic. A permission, connection, or focus change can
  interrupt it after part of the text was sent. Do not blindly retry the
  entire string; a successful send is not an application commit acknowledgement.

## X11

The display backend maps physical HID keys through XKB key names and injects
with XTEST. Text uses Unicode symbols available in the current map, including
Shift when needed. By default the SDK does not modify the X server's map. If a
character is unmapped, `TypeText` returns `desktop.ErrUnsupportedInput`
before sending any part of the string. Text requires usable focus and a
neutral XKB/key state; it stops if focus, key state, or a needed mapping
changes during delivery.

With `WithInput()` and the built-in X11 backend, explicitly add
`WithX11TemporaryTextKeymap()` to allow leasing unused keycodes for otherwise
unmapped characters. The provider-level option is
`x11.Options.AllowTemporaryTextKeymap`. This is for desktop-wide X11 input,
not [window-directed input](../guides/target-sessions.md). A controller can
lease up to 32 unused keycodes and keeps leases until input reset or close.

These changes affect the whole X server. Normal reset or close restores a
leased mapping only if it still matches the SDK's mapping; another client's
changes are not overwritten. Restoration is not guaranteed after a crash,
connection loss, or an unresponsive X server. Use this option only on a
trusted display where temporary shared keymap changes are acceptable. The
focus and map checks do not block local hardware input or make text atomic.
Application and toolkit support for injected Unicode symbols varies.

## Wayland

- **Direct:** the compositor must expose and allow the virtual keyboard
  protocol. Physical keys use evdev codes. Text uses the ordinary virtual
  keyboard for characters it can map. If any character is unmapped, the SDK
  preflights the string and tries it through a second virtual keyboard with
  a temporary Unicode keymap, without changing the physical keyboard map.
  The compositor or focused application may still reject the key events or
  interpret them differently.
- **Portal:** requires a keyboard grant through RemoteDesktop. Physical
  inputs use `NotifyKeyboardKeycode`; text uses `NotifyKeyboardKeysym`
  press/release pairs. Neither guarantees an IME commit.

See [Wayland backends](WAYLAND.md) for capture and consent options.

## Windows and macOS

Windows uses `SendInput` scancodes for physical keys and UTF-16 Unicode events
for text. Windows integrity levels and the target application may block input.
macOS uses Core Graphics key events and `CGEventKeyboardSetUnicodeString`;
Accessibility permission is required. Keys with no reliable native mapping
are rejected rather than guessed.

For touch and pen, see the [digitizer guide](../guides/digitizer.md).
