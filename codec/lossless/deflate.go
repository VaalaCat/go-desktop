package lossless

import (
	"compress/zlib"
	"io"
	"sync"
)

// Independent level-one rectangle codecs use the same compressor pool;
// this avoids retaining a distinct large deflate workspace per codec.
var fastZlibWriters = sync.Pool{New: func() any {
	z, _ := zlib.NewWriterLevel(io.Discard, zlib.BestSpeed)
	return z
}}
