//go:build linux

package main

import (
	"github.com/VaalaCat/go-desktop/frame"
	"testing"
	"time"
)

func TestClockVerifierExactAndUnique(t *testing.T) {
	b, e := frame.New(16, 16, 0)
	if e != nil {
		t.Fatal(e)
	}
	c := newClockVerifier(100 * time.Millisecond)
	start := time.Now()
	color := marker(2)
	b.Pix[0] = byte(color)
	b.Pix[1] = byte(color >> 8)
	b.Pix[2] = byte(color >> 16)
	c.register(2, start, b)
	b.Pix[64] = 1
	c.observe(b, start.Add(10*time.Millisecond))
	b.Pix[64] = 0
	c.observe(b, start.Add(50*time.Millisecond))
	c.observe(b, start.Add(80*time.Millisecond))
	color = marker(3)
	b.Pix[0] = byte(color)
	b.Pix[1] = byte(color >> 8)
	b.Pix[2] = byte(color >> 16)
	c.register(3, start.Add(100*time.Millisecond), b)
	c.observe(b, start.Add(220*time.Millisecond))
	if len(c.exact) != 2 || len(c.ontime) != 1 || c.duplicates != 1 || c.intermediate != 1 || c.exact[0] != 2 || c.exact[1] != 3 {
		t.Fatalf("wrong accounting: %+v", c)
	}
}
