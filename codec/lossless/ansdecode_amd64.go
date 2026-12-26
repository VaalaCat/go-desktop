//go:build amd64 && !purego

package lossless

//go:noescape
func decodeANSLanesAMD64(dst, data []byte, table *[resANSTotal]uint32, states *[4]uint32) bool

func decodeANSLanesNative(dst, data []byte, table *[resANSTotal]uint32, states *[4]uint32) (bool, bool) {
	if len(dst) < 1024 {
		return false, false
	}
	return decodeANSLanesAMD64(dst, data, table, states), true
}
