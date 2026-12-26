// Package wire owns the RFB serialization primitives.
package wire

import (
	"encoding/binary"
	"fmt"
	"io"
)

func Read(r io.Reader, p []byte) error { _, err := io.ReadFull(r, p); return err }
func Write(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, e := w.Write(p)
		if n < 0 || n > len(p) {
			return fmt.Errorf("rfb: invalid write count")
		}
		p = p[n:]
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}
func U16(p []byte) uint16      { return binary.BigEndian.Uint16(p) }
func U32(p []byte) uint32      { return binary.BigEndian.Uint32(p) }
func Put16(p []byte, v uint16) { binary.BigEndian.PutUint16(p, v) }
func Put32(p []byte, v uint32) { binary.BigEndian.PutUint32(p, v) }
func String(r io.Reader, max int) (string, error) {
	var n [4]byte
	if e := Read(r, n[:]); e != nil {
		return "", e
	}
	v := U32(n[:])
	if uint64(v) > uint64(max) {
		return "", fmt.Errorf("rfb: string exceeds limit (%d)", v)
	}
	p := make([]byte, int(v))
	if e := Read(r, p); e != nil {
		return "", e
	}
	return string(p), nil
}
func WriteString(w io.Writer, s string, max int) error {
	if len(s) > max {
		return fmt.Errorf("rfb: string exceeds limit")
	}
	var n [4]byte
	Put32(n[:], uint32(len(s)))
	if e := Write(w, n[:]); e != nil {
		return e
	}
	return Write(w, []byte(s))
}

// FullWriter adapts streams that report a partial successful write before the
// rest of the bytes can be accepted. bufio.Writer otherwise flushes once.
type FullWriter struct{ io.Writer }

func (w FullWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n, e := w.Writer.Write(p)
		if n < 0 || n > len(p) {
			return total, fmt.Errorf("rfb: invalid write count")
		}
		total += n
		p = p[n:]
		if e != nil {
			return total, e
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}
