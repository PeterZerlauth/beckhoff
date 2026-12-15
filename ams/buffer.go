package ams

import (
	"math/bits"
	"sync"
)

// MaxPooledBufferSize is the largest packet buffer the pool recycles;
// larger packets get a fresh, unpooled allocation.
const MaxPooledBufferSize = 1 << 20 // 1 MiB

// The pool uses size classes: powers of two from 1 KiB to 1 MiB. GetBuffer
// rounds up, so a recycled buffer wastes at most 2x. PutBuffer keeps only
// exact class sizes.
//
// The pools store *[]byte boxes, not []byte values: putting a slice into an
// interface would allocate its header on every Put.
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

// GetBuffer returns a buffer of n bytes, pooled when n is within
// MaxPooledBufferSize. The caller owns it: hand it to PutBuffer exactly
// once when done.
func GetBuffer(n int) []byte {
	if n < 1 {
		n = 1
	}
	i := classIndex(n)
	if i < 0 {
		return make([]byte, n) // above the pooled range: not worth keeping
	}
	if pp, ok := bufferPools[i].Get().(*[]byte); ok {
		// The box is no longer needed; recycle it too.
		buf := *pp
		boxPool.Put(pp)
		return buf[:n]
	}
	return make([]byte, 1<<uint(minClassShift+i))[:n]
}

// PutBuffer recycles buf for GetBuffer. Buffers whose capacity is not an
// exact size class are dropped. Callers must call it at most once per
// buffer.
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
