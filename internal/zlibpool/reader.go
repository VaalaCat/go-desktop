// Package zlibpool reuses independent zlib decoders for bounded protocol
// payloads. It does not change the wire format, checksum or stream ownership.
package zlibpool

import (
	"bytes"
	"github.com/klauspost/compress/zlib"
	"io"
	"sync"
)

type decoder struct {
	z    io.ReadCloser
	idle bytes.Reader
}

var readers sync.Pool
var emptyStream = [...]byte{0x78, 0x9c, 0x03, 0, 0, 0, 0, 1}

// Reader owns one borrowed decoder until Close. Closing twice is harmless;
// readers cannot be shared concurrently. Consumers still validate exact
// decompressed length, checksum and remaining compressed input themselves.
type Reader struct{ d *decoder }

func Acquire(src io.Reader) (*Reader, error) {
	d, _ := readers.Get().(*decoder)
	if d == nil {
		z, e := zlib.NewReader(src)
		if e != nil {
			return nil, e
		}
		d = &decoder{z: z}
	} else if e := d.z.(zlib.Resetter).Reset(src, nil); e != nil {
		// The failed reset can retain caller input. Discard this decoder.
		_ = d.z.Close()
		return nil, e
	}
	return &Reader{d: d}, nil
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.d == nil {
		return 0, io.ErrClosedPipe
	}
	return r.d.z.Read(p)
}
func (r *Reader) Close() error {
	d := r.d
	if d == nil {
		return nil
	}
	r.d = nil
	err := d.z.Close()
	// Reset to a fixed empty stream before pooling so no incoming packet
	// or caller-owned source remains referenced across connections.
	d.idle.Reset(emptyStream[:])
	if d.z.(zlib.Resetter).Reset(&d.idle, nil) == nil {
		readers.Put(d)
	}
	return err
}
