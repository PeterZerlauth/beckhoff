package allocator

import (
	"fmt"
	"testing"
)

// BenchmarkGetPutBuffer measures the steady-state pooled Get/Put round trip
// across size classes, including the unpooled range: a warmed pooled
// exchange must not allocate (see TestPoolAllocatorZeroAllocsSteadyState).
func BenchmarkGetPutBuffer(b *testing.B) {
	sizes := []int{64, 512, 4096, 64 * 1024, MaxPooledBufferSize, MaxPooledBufferSize + 1}
	for _, size := range sizes {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				PutBuffer(GetBuffer(size))
			}
		})
	}
}
