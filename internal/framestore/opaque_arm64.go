//go:build arm64 && !purego

package framestore

//go:noescape
func opaqueNEON(row []byte)

func opaque(row []byte) {
	n := len(row) &^ 63
	if n != 0 {
		opaqueNEON(row[:n])
	}
	opaquePortable(row[n:])
}
