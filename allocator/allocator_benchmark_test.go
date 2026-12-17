package allocator

import (
	"fmt"
	"testing"
)

// sink keeps benchmark buffers from being eliminated or stack-allocated by
// escape analysis, so heap activity is actually measured.
var sink []byte

// BenchmarkAllocator measures carve-only traffic: without Free the arena is
// exhausted after Capacity/1024 iterations and the rest falls back to the
// heap. BenchmarkAllocatorRecycle is the steady-state number the packet
// paths actually see.
func BenchmarkAllocator(b *testing.B) {
	pool := NewAllocator(64 << 20)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		buf := pool.Allocate(512)
		sink = buf
	}
}

// BenchmarkAllocatorRecycle measures the steady-state Allocate+Free round
// trip: blocks return to the size-class free list and are reused, so the
// hot path must not allocate.
func BenchmarkAllocatorRecycle(b *testing.B) {
	pool := NewAllocator(64 << 20)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		buf := pool.Allocate(512)
		pool.Free(buf)
		sink = buf
	}
}

func BenchmarkMake(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		buf := make([]byte, 512)
		sink = buf
	}
}

func BenchmarkAllocatorParallel(b *testing.B) {
	pool := NewAllocator(256 << 20)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			buf := pool.Allocate(512)
			_ = buf[0] // read keeps the allocation from being eliminated
		}
	})
}

// BenchmarkAllocatorLarge measures sizes around the pooling limit: the
// largest pooled class (512 KiB) recycles through the arena, while anything
// above it takes a heap make per call that GC reclaims. The old pool pooled
// up to 1 MiB, so this quantifies the fallback cost for the 512 KiB–1 MiB
// band (symbol-transfer payloads).
func BenchmarkAllocatorLarge(b *testing.B) {
	for _, size := range []int{512 << 10, 600 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			pool := NewAllocator(64 << 20)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				buf := pool.Allocate(size)
				pool.Free(buf)
				sink = buf
			}
		})
	}
}
