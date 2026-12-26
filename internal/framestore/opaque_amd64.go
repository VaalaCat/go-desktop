//go:build amd64 && !purego

package framestore

// SSE2 is baseline amd64. The native Go assembler implementation is a
// leaf function, no CGO, runtime feature detection or allocation. Portable
// Go remains selectable with -tags purego and is used for shorter spans.
//
//go:noescape
func opaqueSSE2(row []byte)

func opaque(row []byte) {
	if len(row) < 64 {
		opaquePortable(row)
		return
	}
	opaqueSSE2(row)
}
