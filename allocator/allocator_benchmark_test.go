
package allocator

import (
	"testing"
)

func BenchmarkAllocator(b *testing.B) {
	pool := NewAllocator(64 << 20)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		buf := pool.Allocate(512)
		_ = buf
	}
}

func BenchmarkMake(b *testing.B) {
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		buf := make([]byte, 512)
		_ = buf
	}
}

func BenchmarkAllocatorParallel(b *testing.B) {
	pool := NewAllocator(256 << 20)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			buf := pool.Allocate(512)
			_ = buf
		}
	})
}
