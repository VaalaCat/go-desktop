# RDP touch and pen input

The RDP client and server implement the MS-RDPEI input dynamic channel. It is
separate from keyboard, mouse and clipboard and uses the desktop digitizer
types shared with Native Session. No system touch events are synthesized by
the client; its host supplies events.

Enable the client-side virtual digitizer explicitly, for example
`client.ClientConfig{MaxTouchContacts: 10, ...}` with the usual pinned TLS
configuration. Set `server.ServerConfig.AllowInput` on an authorized desktop.
The server advertises the channel only if its actual source implements
`desktop.TouchSink` and reports touch contacts and implements input reset; RDPEI 2.0 additionally allows
a single pen when the source implements `desktop.PenSink`.

After the first decoded frame and the channel exchange, call
`c.PointerCapabilities()` and `c.InputGeometry(ctx)`. The geometry describes
the displayed capture's coordinate system. Stable contact IDs can be arbitrary
uint32; the adapter leases bounded 8-bit RDPEI contact IDs. Submit related
contacts in one `desktop.TouchFrame` (Down, Move, Up, Cancel) or pen events in
order. Continue pumping `ReadFrame` with a short timeout; the DVC receive
state shares the frame-pump lock and text/mouse retain their existing API.

Protocol-specific boundaries:

- RDPEI's ready message advertises versions, not the server's physical maximum
  or granular pressure/tilt support; `MaxTouches` on the client is the local
  contact budget, not proof that every target accepts all contacts. Capability
  flags indicate the encodable fields for that negotiated wire version. The
  server enforces its source's actual limits and drops optional attributes the
  source cannot represent.
- Pressure is quantized to the standard 0–1024 range; pen tilt to integer
  degrees. Touch hover isn't converted to clicks. Touch rectangle/orientation
  and pen rotation are parsed but are not represented by the current desktop
  input model.
- Touch/pen timing is sent without timestamp remoting. Single-pen mode only.
- The client rejects stale local view generations. A source geometry change
  during the RDPEI channel lifetime invalidates the server's initial mapping;
  input fails closed and the channel must be re-established rather than
  injecting against a stale coordinate map. Ordinary RDP view resizing without
  touch is unchanged.
- On disconnect or dynamic-channel close, owned active contacts are canceled.
  No synthetic mouse fallback; an unsupported target reports no digitizer.
- The independent input channel requires the existing RDP authentication and
  server input authorization. Filesystem access and device installation are not
  part of this API.

Reference: [MS-RDPEI](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-rdpei/).
