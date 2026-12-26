package frame

// CVPixelBufferHandle is a borrowed CoreVideo/IOSurface resource handle.
// Valid only while the associated Surface lease is retained; never serialize
// this or pass into another process. The handle contains no mapped pixels.
type CVPixelBufferHandle struct {
	PixelBuffer uintptr
	IOSurface   uintptr
}
