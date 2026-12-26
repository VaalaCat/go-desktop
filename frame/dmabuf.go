package frame

// DMABufPlane is a native image plane. FD is borrowed, never close it in
// the consumer. Stride and Offset are in bytes.
type DMABufPlane struct {
	FD     int
	Stride uint32
	Offset uint32
}

// DMABufHandle describes a local-process Linux DMA-BUF image. FourCC and
// Modifier are DRM format and layout identifiers; Planes are all borrowed
// and read-only for the lifetime of the associated Surface lease. Importers
// validate device/format/modifier support and retain the lease through GPU
// completion. Never serialize FDs or close them directly.
type DMABufHandle struct {
	FourCC   uint32
	Modifier uint64
	// YInverted requires origin correction by a renderer/importer.
	YInverted bool
	Planes    []DMABufPlane
}
