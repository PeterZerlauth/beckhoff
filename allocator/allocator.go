// Package allocator provides a recycling arena allocator for the byte
// buffers used by the packet paths of ams, client, server and router.
//
// Allocate carves blocks from a preallocated arena and, in steady state,
// never touches the garbage collector: Free returns blocks to size-class
// free lists that later allocations reuse, so a long-lived connection
// settles at zero allocations per read/write. Requests beyond the largest
// size class, and ones the arena can no longer hold, fall back to the
// heap; those buffers are garbage collected normally.
//
// Construct with NewAllocator; the zero value is not usable.
package allocator

import (
	"fmt"
	"math/bits"
	"sync"
)

// DefaultArenaSize is the arena size of the package-level Default pool
// shared by the packet paths. 16 MiB matches the previous pool
// implementation.
const DefaultArenaSize = 16 << 20 // 16 MiB

// Size classes are powers of two from 1 KiB to 512 KiB. The largest class
// is the pooling limit: larger requests bypass the arena and come from
// the heap, which the uploaded API tests require (a 1000000-byte request
// must not consume arena space).
const (
	minClassShift = 10 // 1 KiB
	classCount    = 10
	maxClassShift = minClassShift + classCount - 1 // 512 KiB
)

// alignment is the required alignment of returned buffers. Every class
// size is a multiple of it, and the Go runtime hands out the arena base
// 16-byte aligned, so all buffers from the arena satisfy it.
const alignment = 16

// Allocator is a concurrency-safe recycling arena allocator. Blocks up to
// the largest size class come from the arena; everything else falls back
// to the heap. Used reports arena occupancy (the bump offset), not live
// bytes: Free never decreases it, Reset reclaims it.
//
// Reset is only valid when no allocated buffer is live: it rewinds the
// arena and reuses the same memory for subsequent allocations, which
// would silently corrupt any outstanding references.
type Allocator struct {
	mu       sync.Mutex
	arena    []byte
	used     int                  // bump offset into arena
	freelist [classCount][][]byte // one LIFO list per size class
}

// NewAllocator returns an Allocator with an arena of arenaSize bytes.
func NewAllocator(arenaSize int) *Allocator {
	return &Allocator{arena: make([]byte, arenaSize)}
}

// Default is the package-level allocator shared by the ams, client,
// server and router packet paths.
var Default = NewAllocator(DefaultArenaSize)

// Allocate returns a buffer of n bytes. Zero returns nil, negative panics.
// Pooled sizes come from the arena (reusing a freed block of the same
// class when available); the returned buffer has length n and capacity
// equal to its class size, which is what Free keys on. Larger or
// arena-exhausted requests fall back to the heap without consuming arena
// space.
func (a *Allocator) Allocate(n int) []byte {
	if n < 0 {
		panic(fmt.Sprintf("allocator: negative size %d", n))
	}
	if n == 0 {
		return nil
	}

	i := classIndex(n)
	if i < 0 {
		return make([]byte, n) // beyond the largest class: heap
	}
	size := 1 << (minClassShift + i)

	a.mu.Lock()
	if l := len(a.freelist[i]); l > 0 {
		buf := a.freelist[i][l-1]
		a.freelist[i][l-1] = nil // drop the stale reference before truncating
		a.freelist[i] = a.freelist[i][:l-1]
		a.mu.Unlock()
		return buf[:n]
	}
	if a.used+size <= len(a.arena) {
		// Three-index slice: clip the capacity to the class size or
		// Free would reject the block and callers could append past it.
		buf := a.arena[a.used : a.used+size : a.used+size]
		a.used += size
		a.mu.Unlock()
		return buf[:n]
	}
	a.mu.Unlock()

	// Arena exhausted: heap block that still carries an exact class
	// capacity, so Free recycles it like any other.
	return make([]byte, size)[:n]
}

// Free returns buf to the allocator for reuse. Buffers whose capacity is
// not an exact size class (heap fallbacks beyond the largest class, user
// slices) are dropped. Used never decreases: it reports arena occupancy,
// which Reset reclaims. Callers must call Free at most once per buffer.
func (a *Allocator) Free(buf []byte) {
	c := cap(buf)
	if c < 1<<minClassShift || c > 1<<maxClassShift || c&(c-1) != 0 {
		return
	}
	i := bits.Len(uint(c)) - 1 - minClassShift
	a.mu.Lock()
	a.freelist[i] = append(a.freelist[i], buf)
	a.mu.Unlock()
}

// Used reports arena occupancy in bytes.
func (a *Allocator) Used() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.used
}

// Capacity reports the arena size in bytes.
func (a *Allocator) Capacity() int {
	return len(a.arena)
}

// Available reports unoccupied arena bytes.
func (a *Allocator) Available() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.arena) - a.used
}

// Reset reclaims the whole arena; subsequent allocations reuse the same
// memory at the same addresses. Only call it when no allocated buffer is
// live; the allocator cannot check that.
func (a *Allocator) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.used = 0
	for i := range a.freelist {
		a.freelist[i] = nil
	}
}

// classIndex returns the index of the smallest size class that fits size,
// or -1 when size exceeds the largest class.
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
