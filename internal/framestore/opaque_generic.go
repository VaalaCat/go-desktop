//go:build (!amd64 && !arm64) || purego

package framestore

func opaque(row []byte) { opaquePortable(row) }
