package lossless

import "sync"

// Scratch helpers retain bounded worker-owned storage, never a compressed
// packet or a published frame. Callers overwrite every byte they consume.
const maxCodecScratch = 1 << 20

type maskScratch struct{ mask, values []byte }

var maskPool = sync.Pool{New: func() any { return new(maskScratch) }}

func acquireMask(n int) *maskScratch {
	s := maskPool.Get().(*maskScratch)
	m := (n + 7) / 8
	if cap(s.mask) < m {
		s.mask = make([]byte, m)
	} else {
		s.mask = s.mask[:m]
		clear(s.mask)
	}
	s.values = s.values[:0]
	return s
}
func releaseMask(s *maskScratch) {
	if cap(s.mask) > maxCodecScratch {
		s.mask = nil
	} else {
		s.mask = s.mask[:0]
	}
	if cap(s.values) > maxCodecScratch {
		s.values = nil
	} else {
		s.values = s.values[:0]
	}
	maskPool.Put(s)
}

type byteScratch struct{ data []byte }

var bytePool = sync.Pool{New: func() any { return new(byteScratch) }}

func acquireBytes(n int) *byteScratch {
	s := bytePool.Get().(*byteScratch)
	if cap(s.data) < n {
		s.data = make([]byte, n)
	} else {
		s.data = s.data[:n]
	}
	return s
}
func releaseBytes(s *byteScratch) {
	if cap(s.data) > maxCodecScratch {
		s.data = nil
	} else {
		s.data = s.data[:0]
	}
	bytePool.Put(s)
}

type rankScratch struct{ ranks []uint16 }

var rankPool = sync.Pool{New: func() any { return new(rankScratch) }}

func acquireRanks(n int) *rankScratch {
	s := rankPool.Get().(*rankScratch)
	if cap(s.ranks) < n {
		s.ranks = make([]uint16, n)
	} else {
		s.ranks = s.ranks[:n]
	}
	return s
}
func releaseRanks(s *rankScratch) {
	if cap(s.ranks) > maxCodecScratch/2 {
		s.ranks = nil
	} else {
		s.ranks = s.ranks[:0]
	}
	rankPool.Put(s)
}
