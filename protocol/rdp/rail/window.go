package rail

// Windowing Alternate Secondary Drawing Orders (MS-RDPERP 2.2.1.3).
// WindowID is session-local; it must never directly identify a host object.
const (
	windowHeader  byte   = 0x2e
	windowType    uint32 = 0x01000000
	desktopType   uint32 = 0x04000000
	windowNew     uint32 = 0x10000000
	windowDeleted uint32 = 0x20000000
)
const (
	fieldOwner         uint32 = 0x2
	fieldTitle         uint32 = 0x4
	fieldStyle         uint32 = 0x8
	fieldShow          uint32 = 0x10
	fieldRects         uint32 = 0x100
	fieldVisibility    uint32 = 0x200
	fieldSize          uint32 = 0x400
	fieldOffset        uint32 = 0x800
	fieldVisibleOffset uint32 = 0x1000
	fieldClientOffset  uint32 = 0x4000
	fieldClientDelta   uint32 = 0x8000
	fieldClientSize    uint32 = 0x10000
)
const allWindowFields = fieldOwner | fieldTitle | fieldStyle | fieldShow | fieldRects | fieldVisibility | fieldSize | fieldOffset | fieldVisibleOffset | fieldClientOffset | fieldClientDelta | fieldClientSize

func orderHeader(flags uint32) []byte { return u32(u16([]byte{windowHeader}, 0), flags) }
func sealOrder(b []byte) ([]byte, error) {
	if len(b) > 65535 {
		return nil, ErrMalformed
	}
	le.PutUint16(b[1:], uint16(len(b)))
	return b, nil
}

// WindowState encodes a fully visible, rectangular window, without icons,
// shell integration or native window-management operations.
type WindowState struct {
	ID, Owner            uint32
	Style, ExtendedStyle uint32
	Show                 uint8
	Title                string
	X, Y                 int32
	Width, Height        uint16
	New                  bool
}

func (w WindowState) MarshalBinary() ([]byte, error) {
	if w.ID == 0 || w.Width == 0 || w.Height == 0 || w.Width > 32767 || w.Height > 32767 {
		return nil, ErrMalformed
	}
	if w.Show != 0 && w.Show != 2 && w.Show != 3 && w.Show != 5 {
		return nil, ErrMalformed
	}
	title, err := encodeString(w.Title, 520, false)
	if err != nil {
		return nil, err
	}
	flags := windowType | allWindowFields
	if w.New {
		flags |= windowNew
	}
	b := u32(orderHeader(flags), w.ID)
	b = u32(u32(u32(b, w.Owner), w.Style), w.ExtendedStyle)
	b = append(b, w.Show)
	b = append(u16(b, uint16(len(title))), title...)
	offset := func(b []byte) []byte { return u32(u32(b, uint32(w.X)), uint32(w.Y)) }
	size := func(b []byte) []byte { return u32(u32(b, uint32(w.Width)), uint32(w.Height)) }
	rect := func(b []byte) []byte { return u16(u16(u16(u16(u16(b, 1), 0), 0), w.Width), w.Height) }
	b = size(offset(b))   // client area offset, then client area size
	b = offset(b)         // window offset
	b = u32(u32(b, 0), 0) // client delta
	b = size(b)
	b = rect(b)
	b = offset(b)
	b = rect(b)
	return sealOrder(b)
}
func DeleteWindow(id uint32) ([]byte, error) {
	if id == 0 {
		return nil, ErrMalformed
	}
	return sealOrder(u32(orderHeader(windowType|windowDeleted), id))
}

// DesktopOrder differs from a framebuffer: it describes the client's view
// of monitored RemoteApp windows. IDs must already have been announced.
type DesktopOrder struct {
	Hooked, Begin, Complete bool
	Active                  uint32
	ZOrder                  []uint32
}

func (d DesktopOrder) MarshalBinary() ([]byte, error) {
	if len(d.ZOrder) > 255 || d.Begin && !d.Hooked || d.Complete && d.Begin {
		return nil, ErrMalformed
	}
	flags := desktopType
	if d.Hooked {
		flags |= 0x2
	}
	if d.Begin {
		flags |= 0x8
	}
	if d.Complete {
		flags |= 0x4
	}
	if d.ZOrder != nil {
		flags |= 0x20
		if d.Active != 0 {
			flags |= 0x10
		}
	}
	if flags == desktopType || d.Active != 0 && d.ZOrder == nil {
		return nil, ErrMalformed
	}
	ids := make(map[uint32]bool, len(d.ZOrder))
	for _, id := range d.ZOrder {
		if id == 0 || ids[id] {
			return nil, ErrMalformed
		}
		ids[id] = true
	}
	if d.Active != 0 && !ids[d.Active] {
		return nil, ErrMalformed
	}
	b := orderHeader(flags)
	if d.Active != 0 {
		b = u32(b, d.Active)
	}
	if d.ZOrder != nil {
		b = append(b, byte(len(d.ZOrder)))
		for _, id := range d.ZOrder {
			b = u32(b, id)
		}
	}
	return sealOrder(b)
}

// MapSurfaceToWindow is the RDPEGFX mapping payload (command 0x0015).
// Unlike MapSurfaceToOutput, the surface belongs to a RAIL window.
const MapSurfaceToWindowCommand uint16 = 0x0015

type MapSurfaceToWindow struct {
	SurfaceID     uint16
	WindowID      uint64
	Width, Height uint32
}

func (m MapSurfaceToWindow) MarshalBinary() ([]byte, error) {
	if m.WindowID == 0 || m.Width == 0 || m.Height == 0 {
		return nil, ErrMalformed
	}
	b := le.AppendUint64(u16(nil, m.SurfaceID), m.WindowID)
	return u32(u32(b, m.Width), m.Height), nil
}
func ParseMapSurfaceToWindow(b []byte) (MapSurfaceToWindow, error) {
	if len(b) != 18 {
		return MapSurfaceToWindow{}, ErrMalformed
	}
	m := MapSurfaceToWindow{le.Uint16(b), le.Uint64(b[2:]), le.Uint32(b[10:]), le.Uint32(b[14:])}
	if m.WindowID == 0 || m.Width == 0 || m.Height == 0 {
		return MapSurfaceToWindow{}, ErrMalformed
	}
	return m, nil
}

// WindowOrder is one validated Windowing Alternate Secondary Drawing Order.
// This initial decoder accepts the rectangular window subset and desktop
// synchronization described by this package. It fails closed on other order
// types rather than treating unknown bytes as desktop pixels.
type WindowOrder struct {
	Window  *WindowState
	Deleted uint32
	Desktop *DesktopOrder
}

// ParseWindowOrder parses one alternate-secondary order and returns remaining
// bytes. The caller must enforce the enclosing drawing-order count.
func ParseWindowOrder(b []byte) (WindowOrder, []byte, error) {
	if len(b) < 7 || b[0] != windowHeader {
		return WindowOrder{}, nil, ErrMalformed
	}
	n := int(le.Uint16(b[1:]))
	if n < 7 || n > len(b) {
		return WindowOrder{}, nil, ErrMalformed
	}
	flags := le.Uint32(b[3:])
	data, rest := b[7:n], b[n:]
	if flags == windowType|windowDeleted {
		if len(data) != 4 || le.Uint32(data) == 0 {
			return WindowOrder{}, nil, ErrMalformed
		}
		return WindowOrder{Deleted: le.Uint32(data)}, rest, nil
	}
	if flags&0x0f000000 == desktopType {
		if flags&^(desktopType|0x3f) != 0 {
			return WindowOrder{}, nil, ErrUnsupported
		}
		d := DesktopOrder{Hooked: flags&2 != 0, Begin: flags&8 != 0, Complete: flags&4 != 0}
		if flags&1 != 0 {
			return WindowOrder{}, nil, ErrUnsupported
		} // non-monitored desktop
		if flags&0x10 != 0 {
			if len(data) < 4 {
				return WindowOrder{}, nil, ErrMalformed
			}
			d.Active = le.Uint32(data)
			data = data[4:]
		}
		if flags&0x20 != 0 {
			if len(data) < 1 {
				return WindowOrder{}, nil, ErrMalformed
			}
			count := int(data[0])
			data = data[1:]
			if len(data) != count*4 {
				return WindowOrder{}, nil, ErrMalformed
			}
			d.ZOrder = make([]uint32, count)
			for i := range d.ZOrder {
				d.ZOrder[i] = le.Uint32(data[i*4:])
			}
			data = nil
		}
		if len(data) != 0 {
			return WindowOrder{}, nil, ErrMalformed
		}
		return WindowOrder{Desktop: &d}, rest, nil
	}
	if flags&^windowNew != windowType|allWindowFields {
		return WindowOrder{}, nil, ErrUnsupported
	}
	if len(data) < 19 {
		return WindowOrder{}, nil, ErrMalformed
	}
	w := WindowState{ID: le.Uint32(data), Owner: le.Uint32(data[4:]), Style: le.Uint32(data[8:]), ExtendedStyle: le.Uint32(data[12:]), Show: data[16], New: flags&windowNew != 0}
	titleLen := int(le.Uint16(data[17:]))
	data = data[19:]
	if titleLen > len(data) {
		return WindowOrder{}, nil, ErrMalformed
	}
	title, err := decodeString(data[:titleLen], 520, false)
	if err != nil {
		return WindowOrder{}, nil, err
	}
	w.Title = title
	data = data[titleLen:]
	// All supported fields carry one complete rectangular geometry, with no
	// client-area delta and no clip shape. Refuse partial/window-mask orders.
	if len(data) != 68 {
		return WindowOrder{}, nil, ErrMalformed
	}
	cx, cy := int32(le.Uint32(data)), int32(le.Uint32(data[4:]))
	cw, ch := le.Uint32(data[8:]), le.Uint32(data[12:])
	w.X, w.Y = int32(le.Uint32(data[16:])), int32(le.Uint32(data[20:]))
	width, height := le.Uint32(data[32:]), le.Uint32(data[36:])
	if w.ID == 0 || width == 0 || height == 0 || width > 32767 || height > 32767 || cx != w.X || cy != w.Y || cw != width || ch != height || le.Uint32(data[24:]) != 0 || le.Uint32(data[28:]) != 0 {
		return WindowOrder{}, nil, ErrUnsupported
	}
	w.Width, w.Height = uint16(width), uint16(height)
	validRect := func(d []byte) bool {
		return len(d) == 10 && le.Uint16(d) == 1 && le.Uint16(d[2:]) == 0 && le.Uint16(d[4:]) == 0 && uint32(le.Uint16(d[6:])) == width && uint32(le.Uint16(d[8:])) == height
	}
	if !validRect(data[40:50]) || int32(le.Uint32(data[50:])) != w.X || int32(le.Uint32(data[54:])) != w.Y || !validRect(data[58:]) {
		return WindowOrder{}, nil, ErrUnsupported
	}
	if w.Show != 0 && w.Show != 2 && w.Show != 3 && w.Show != 5 {
		return WindowOrder{}, nil, ErrMalformed
	}
	return WindowOrder{Window: &w}, rest, nil
}
