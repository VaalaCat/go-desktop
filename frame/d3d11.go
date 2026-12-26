package frame

// D3D11TextureHandle identifies an immutable BGRA or NV12 texture owned by a native
// surface lease. Device and Texture are local COM pointers; SharedHandle is
// a legacy DXGI shared-resource handle importable on the same GPU adapter
// (not an NT handle and must not be closed with CloseHandle). The resource is
// valid only while the lease lives; keep it through renderer GPU completion.
type D3D11TextureHandle struct {
	Device, Texture, SharedHandle uintptr
	AdapterLUID                   uint64
	// Subresource is the decoded texture array slice/mip index, zero for capture.
	Subresource uint32
	Capture     D3D11CaptureEvidence
}

// D3D11CaptureEvidence describes the native DXGI acquisition represented by
// one texture lease. CaptureID is unique to a duplication session, Sequence
// is its raw unremapped frame number. DirtyOnly is true only for validated
// single-update, non-coalesced dirty rectangles with no moves/protected data;
// DirtyPixels counts nonoverlapping dirty coverage. This is NOT evidence of
// actual changed pixels or video content (a text repaint can also be dense).
// Decoder textures and sources without validated metadata leave it zero.
type D3D11CaptureEvidence struct {
	CaptureID   uint64
	Sequence    uint64
	DirtyOnly   bool
	DirtyPixels uint64
}
