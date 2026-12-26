package frame

import "weak"

// ReaderIdentity is a comparable, non-owning identity of one immutable pixel
// reader. Unlike a hashed pixel fingerprint it proves object identity, and
// unlike a raw address it cannot alias a subsequent allocation after GC.
// Its zero value means the provider does not expose identity.
type ReaderIdentity struct{ token any }

// IdentityOf creates the identity of an immutable reader object. A provider
// must not reuse the same reader object for unrelated pixels.
func IdentityOf[T any](p *T) ReaderIdentity {
	if p == nil {
		return ReaderIdentity{}
	}
	return ReaderIdentity{weak.Make(p)}
}

// IdentityReader is optional. Providers with reused or mutable reader objects
// must not implement it. The returned identity cannot retain source pixels.
type IdentityReader interface {
	PixelReader
	ReaderIdentity() ReaderIdentity
}

func (b *Buffer) ReaderIdentity() ReaderIdentity { return IdentityOf(b) }

// Identity returns a proof only for an explicitly immutable identity reader.
func Identity(p PixelReader) (ReaderIdentity, bool) {
	if r, ok := p.(IdentityReader); ok {
		id := r.ReaderIdentity()
		return id, id != (ReaderIdentity{})
	}
	return ReaderIdentity{}, false
}
