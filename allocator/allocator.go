// Package allocator provides the Go shapes of Zig's standard-library
// allocators: the Allocator interface and PoolAllocator, a fixed-arena
// size-class pool with dynamic fallback. Callers own their allocator, or
// use the package-level GetBuffer/PutBuffer convenience API backed by
// one shared default pool.
package allocator

import (
	"math/bits"
	"sync"
)

// defaultPool backs the package-level GetBuffer/PutBuffer convenience
// API: the single pool the router/client/server packet paths share.
var defaultPool PoolAllocator

// GetBuffer returns a buffer of n bytes from the default pool, pooled
// when n is within MaxPooledBufferSize. The caller owns it: hand it to
// PutBuffer exactly once when done.
func GetBuffer(n int) []byte { return defaultPool.Alloc(n) }

// PutBuffer recycles buf for GetBuffer. Buffers whose capacity is not an
// exact size class are dropped. Callers must call it at most once per
// buffer.
func PutBuffer(buf []byte) { defaultPool.Free(buf) }

// DefaultArenaSize is the fixed array PoolAllocator bump-allocates from
// when it is constructed without one. It bounds the steady-state
// allocation for typical servers; requests beyond it (or beyond the
// largest size class) allocate dynamically.
const DefaultArenaSize = 16 << 20 // 16 MiB

// MaxPooledBufferSize is the largest buffer the pool recycles; larger
// buffers get a fresh, unpooled allocation.
const MaxPooledBufferSize = 1 << 20 // 1 MiB

// Allocator hands out byte buffers and takes them back when done — the
// Go shape of Zig's std.mem.Allocator. Alloc returns a buffer of at
// least size bytes; Free recycles a buffer that came from Alloc. Every
// buffer must be Free'd exactly once: a double Free corrupts the pool.
type Allocator interface {
	Alloc(size int) []byte
	Free(buf []byte)
}

// The pool uses size classes: powers of two from 1 KiB to 1 MiB. Alloc
// rounds up, so a recycled buffer wastes at most 2x. Free keeps only
// exact class sizes.
const (
	minClassShift = 10 // 1 KiB
	maxClassShift = 20 // 1 MiB
	numClasses    = maxClassShift - minClassShift + 1
)

// PoolAllocator serves buffers from a fixed arena with per-size-class
// LIFO free lists, in the spirit of Zig's FixedBufferAllocator crossed
// with MemoryPoolAllocator:
//
//   - Alloc first reuses a recycled block of the right size class;
//   - otherwise it bump-carves a block from the fixed arena;
//   - a request larger than the biggest class, or one the exhausted
//     arena can no longer hold, allocates dynamically instead.
//
// Free recycles any buffer whose capacity is an exact size class,
// regardless of where it came from — arena blocks and dynamic blocks
// share the free lists. The arena therefore bounds the steady-state
// allocation, while churn beyond it degrades gracefully to make().
//
// The zero value is ready to use (the arena is allocated lazily on
// first use); a PoolAllocator must not be copied.
type PoolAllocator struct {
	mu       sync.Mutex
	arena    []byte               // fixed array; nil until first use or NewPoolAllocator
	offset   int                  // next free byte in the arena
	freelist [numClasses][][]byte // one LIFO list per size class
}

var _ Allocator = (*PoolAllocator)(nil)

// NewPoolAllocator returns a pool whose fixed array holds arenaSize
// bytes. Sizes below 1 defer to the lazy DefaultArenaSize.
func NewPoolAllocator(arenaSize int) *PoolAllocator {
	p := &PoolAllocator{}
	if arenaSize > 0 {
		p.arena = make([]byte, arenaSize)
	}
	return p
}

// Alloc returns a buffer of size bytes, pooled when size is within
// MaxPooledBufferSize. The caller owns it: hand it to Free exactly once
// when done.
func (p *PoolAllocator) Alloc(size int) []byte {
	if size < 1 {
		size = 1
	}
	i := classIndex(size)
	if i < 0 {
		return make([]byte, size) // request beyond the largest class: dynamic
	}
	classSize := 1 << (minClassShift + i)

	p.mu.Lock()
	if n := len(p.freelist[i]); n > 0 {
		buf := p.freelist[i][n-1]
		p.freelist[i][n-1] = nil // drop the stale reference before truncating
		p.freelist[i] = p.freelist[i][:n-1]
		p.mu.Unlock()
		return buf[:size]
	}
	if p.arena == nil {
		p.arena = make([]byte, DefaultArenaSize)
	}
	if p.offset+classSize <= len(p.arena) {
		// Three-index slice: the arena's cap spans everything past the
		// block, so clip it to the class size or Free would reject the
		// block and callers could append past it.
		buf := p.arena[p.offset : p.offset+classSize : p.offset+classSize]
		p.offset += classSize
		p.mu.Unlock()
		return buf[:size]
	}
	p.mu.Unlock()

	// Arena exhausted: allocate dynamically. The block still carries an
	// exact class capacity, so Free recycles it like any other.
	return make([]byte, classSize)[:size]
}

// Free recycles buf for Alloc. Buffers whose capacity is not an exact
// size class are dropped. Callers must call it at most once per buffer.
func (p *PoolAllocator) Free(buf []byte) {
	c := cap(buf)
	if c < 1<<minClassShift || c > 1<<maxClassShift || c&(c-1) != 0 {
		return
	}
	i := bits.Len(uint(c)) - 1 - minClassShift

	p.mu.Lock()
	p.freelist[i] = append(p.freelist[i], buf)
	p.mu.Unlock()
}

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
