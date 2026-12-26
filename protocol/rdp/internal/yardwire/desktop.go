// Copyright (c) Tailscale Inc & contributors
// SPDX-License-Identifier: BSD-3-Clause
package rdp

import upstream "github.com/tailscale/yardparty/rdp"

type Frame = upstream.Frame
type Move = upstream.Move
type MouseButton = upstream.MouseButton
type MouseEvent = upstream.MouseEvent
type KeyEvent = upstream.KeyEvent
type Desktop = upstream.Desktop
type ConnInfo = upstream.ConnInfo

const (
	ButtonNone       = upstream.ButtonNone
	ButtonLeft       = upstream.ButtonLeft
	ButtonRight      = upstream.ButtonRight
	ButtonMiddle     = upstream.ButtonMiddle
	ButtonX1         = upstream.ButtonX1
	ButtonX2         = upstream.ButtonX2
	ToggleScrollLock = upstream.ToggleScrollLock
	ToggleNumLock    = upstream.ToggleNumLock
	ToggleCapsLock   = upstream.ToggleCapsLock
	ToggleKanaLock   = upstream.ToggleKanaLock
)

type inputSink interface {
	key(KeyEvent)
	mouse(MouseEvent)
	sync(uint32)
}
