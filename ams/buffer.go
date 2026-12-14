package ams

import (
	"math/bits"
	"sync"
)

// MaxPooledBufferSize is the largest packet buffer the pool recycles:
// packets up to this size are served from reused buffers — zero allocations
// once the pool is warm — while larger packets get a fresh allocation that
// is not pooled.
const MaxPooledBufferSize = 1 << 20 // 1 MiB

// The pool is organised in size classes, powers of two from 1 KiB to 1 MiB.
// GetBuffer rounds a request up to its class, so a recycled buffer is never
// smaller than asked for and the waste is bounded by 2x. PutBuffer only
// recycles buffers whose capacity is exactly a class size, so foreign
// buffers are dropped to the GC instead of polluting a class.
//
// The pools store *[]byte boxes rather than []byte values: boxing a 3-word
// slice into an interface allocates the slice header on every Put, which
// would defeat the pool. A box is a single pointer — a direct interface
// value — and the boxes themselves are recycled through boxPool, so a
// steady-state Get/Put cycle allocates nothing at all.
const (
	minClassShift = 10 // 1 KiB
	maxClassShift = 20 // 1 MiB
	numClasses    = maxClassShift - minClassShift + 1
)

var (
	bufferPools [numClasses]sync.Pool // *[]byte, one pool per size class
	boxPool     sync.Pool             // *[]byte, spare boxes for PutBuffer
)

// classIndex returns the index of the smallest size class that fits size, or
// -1 when size exceeds MaxPooledBufferSize.
func classIndex(size int) int {
	if size <= 1<<minClassShift {
		return 0
	}
	i := bits.Len(uint(size-1)) - minClassShift
	if i > maxClassShift-minClassShift {
		return -1
	}
	return i
}

// GetBuffer returns a buffer of n bytes, served from the size-class pool
// when n is within MaxPooledBufferSize — zero allocations once the pool is
// warm — and freshly allocated above it. The caller owns the buffer: hand it
// to PutBuffer exactly once when done to recycle it, or drop it to the GC.
func GetBuffer(n int) []byte {
	if n < 1 {
		n = 1
	}
	i := classIndex(n)
	if i < 0 {
		return make([]byte, n) // above the pooled range: not worth keeping
	}
	if pp, ok := bufferPools[i].Get().(*[]byte); ok {
		// Recycle the box itself: it is no longer needed once the slice
		// header has been read out of it.
		buf := *pp
		boxPool.Put(pp)
		return buf[:n]
	}
	return make([]byte, 1<<uint(minClassShift+i))[:n]
}

// PutBuffer recycles buf for reuse by GetBuffer. Only buffers whose capacity
// is exactly a size class within the pooled range are kept; anything else
// (foreign capacities, oversized buffers) is dropped to the GC. PutBuffer
// transfers ownership: callers must call it at most once per buffer.
func PutBuffer(buf []byte) {
	c := cap(buf)
	if c < 1<<minClassShift || c > 1<<maxClassShift || c&(c-1) != 0 {
		return
	}
	i := bits.Len(uint(c)) - 1 - minClassShift

	var pp *[]byte
	if b, ok := boxPool.Get().(*[]byte); ok {
		pp = b // recycled box: zero allocations
	} else {
		pp = new([]byte)
	}
	*pp = buf
	bufferPools[i].Put(pp)
}
