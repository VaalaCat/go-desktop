package darwin

import "sync"

// virtualSlots bounds simultaneous private display ownership and prevents two
// concurrent opens of the same monitor identity. Failed close deliberately
// retains a reservation: the WindowServer may still own that display.
type virtualSlots struct {
	mu       sync.Mutex
	bySerial map[uint32]uint32 // zero display ID denotes pending creation
}

func (v *virtualSlots) reserve(serial uint32, replacement bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.bySerial[serial]; exists {
		return false
	}
	limit := 1
	if replacement {
		limit = 2
	}
	if len(v.bySerial) >= limit {
		return false
	}
	if v.bySerial == nil {
		v.bySerial = make(map[uint32]uint32)
	}
	v.bySerial[serial] = 0
	return true
}
func (v *virtualSlots) created(serial, id uint32) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.bySerial[serial]; exists {
		v.bySerial[serial] = id
	}
}
func (v *virtualSlots) release(serial uint32) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.bySerial, serial)
}
func (v *virtualSlots) owns(id uint32) bool {
	if id == 0 {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, d := range v.bySerial {
		if d == id {
			return true
		}
	}
	return false
}
func (v *virtualSlots) busyOrOwns(id uint32) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, d := range v.bySerial {
		if d == 0 || d == id {
			return true
		}
	}
	return false
}
