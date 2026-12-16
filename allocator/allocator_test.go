package allocator

import (
	"testing"
)

// newTestPool returns a pool with a small arena: most tests exercise the
// free lists, and a tight arena keeps the dynamic fallback honest.
func newTestPool() *PoolAllocator { return NewPoolAllocator(4 << 20) }

func TestPoolAllocatorClasses(t *testing.T) {
	tests := []struct {
		name    string
		size    int
		wantCap int // expected capacity of the buffer class
		pooled  bool
	}{
		{"tiny", 1, 1 << minClassShift, true},
		{"control packet", 100, 1 << minClassShift, true},
		{"exactly 1 KiB", 1 << minClassShift, 1 << minClassShift, true},
		{"just over 1 KiB", (1 << minClassShift) + 1, 2 << minClassShift, true},
		{"notification frame", 200, 1 << minClassShift, true},
		{"large read", 64 * 1024, 64 * 1024, true},
		{"exactly 1 MiB", MaxPooledBufferSize, MaxPooledBufferSize, true},
		{"over 1 MiB", MaxPooledBufferSize + 1, 0, false},
		{"10 MiB packet", 10 * 1024 * 1024, 0, false},
	}

	p := newTestPool()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := p.Alloc(tt.size)
			if len(buf) != tt.size {
				t.Fatalf("len = %d, want %d", len(buf), tt.size)
			}
			if !tt.pooled {
				if cap(buf) != tt.size {
					t.Errorf("cap = %d, want the exact requested %d (not pooled)", cap(buf), tt.size)
				}
				p.Free(buf) // must be a no-op for oversized buffers
				return
			}
			if cap(buf) != tt.wantCap {
				t.Errorf("cap = %d, want class size %d", cap(buf), tt.wantCap)
			}
			if cap(buf) < tt.size {
				t.Fatalf("cap %d < requested %d", cap(buf), tt.size)
			}
			p.Free(buf)
		})
	}
}

func TestPoolAllocatorSmallRequests(t *testing.T) {
	// Zero and negative requests clamp to a 1-byte buffer.
	p := newTestPool()
	for _, size := range []int{0, -5} {
		buf := p.Alloc(size)
		if len(buf) != 1 {
			t.Fatalf("Alloc(%d) len = %d, want 1", size, len(buf))
		}
		if cap(buf) != 1<<minClassShift {
			t.Errorf("Alloc(%d) cap = %d, want the 1 KiB class", size, cap(buf))
		}
		buf[0] = 7
		p.Free(buf) // recycling itself is covered by TestPoolAllocatorRecycles
	}
}

func TestPoolAllocatorRecycles(t *testing.T) {
	p := newTestPool()
	buf := p.Alloc(100)
	base := &buf[0]
	p.Free(buf)

	// A single Free->Alloc round trip must hand the same block back.
	got := p.Alloc(50)
	if len(got) != 50 {
		t.Fatalf("len = %d, want 50", len(got))
	}
	if &got[0] != base {
		t.Error("Free->Alloc did not recycle the pooled buffer")
	}
	p.Free(got)
}

func TestPoolAllocatorDropsForeignCapacities(t *testing.T) {
	p := newTestPool()

	// A buffer whose capacity is not a size class must not enter a free list.
	foreign := make([]byte, 1500) // cap 1500, not a power of two
	p.Free(foreign)

	// The 2 KiB class must still serve exact 2 KiB buffers only.
	buf := p.Alloc(1500)
	if cap(buf) != 2<<minClassShift {
		t.Errorf("cap = %d, want 2 KiB class", cap(buf))
	}
	p.Free(buf)

	// Oversized and tiny buffers are dropped, never pooled.
	p.Free(make([]byte, MaxPooledBufferSize+1))
	p.Free(make([]byte, 0))
}

func TestPoolAllocatorZeroAllocsSteadyState(t *testing.T) {
	// Warm the pool, then measure: a warmed Alloc/Free must not allocate.
	p := newTestPool()
	p.Free(p.Alloc(100))

	allocs := testing.AllocsPerRun(1000, func() {
		b := p.Alloc(100)
		p.Free(b)
	})
	if allocs != 0 {
		t.Errorf("steady-state Alloc/Free allocated %.2f times per run, want 0", allocs)
	}
}

func TestPoolAllocatorConcurrent(t *testing.T) {
	// Hammer the pool from several goroutines: handed-out buffers must stay
	// usable and recyclable.
	p := newTestPool()
	const goroutines, iters = 8, 500
	done := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < iters; i++ {
				buf := p.Alloc(100 + i%1000)
				buf[0] = byte(i)
				p.Free(buf)
			}
		}()
	}
	for g := 0; g < goroutines; g++ {
		<-done
	}
}

// TestConcurrentAllocAcrossClasses hammers the pool across every size-class
// boundary, including the unpooled range, so the class arithmetic runs under
// concurrency with realistic mixed sizes.
func TestConcurrentAllocAcrossClasses(t *testing.T) {
	p := newTestPool()
	sizes := []int{
		1, 512, 1 << minClassShift, (1 << minClassShift) + 1,
		2 << minClassShift, 64 * 1024,
		MaxPooledBufferSize - 1, MaxPooledBufferSize, MaxPooledBufferSize + 1,
		5 << 20,
	}
	const goroutines, iters = 8, 300
	done := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < iters; i++ {
				buf := p.Alloc(sizes[(g+i)%len(sizes)])
				buf[0] = byte(i)
				p.Free(buf)
			}
		}()
	}
	for g := 0; g < goroutines; g++ {
		<-done
	}
}

// TestConcurrentAllocNoAliasing detects the double-Free failure mode: if a
// buffer ever entered a free list twice, two concurrent Alloc calls could
// hand out the same backing array and silently corrupt each other. Every
// goroutine holds its buffer until all of them have one, so no two may
// share an array.
func TestConcurrentAllocNoAliasing(t *testing.T) {
	p := newTestPool()
	const goroutines = 16
	const size = 4096 // one class

	// Warm the pool so the concurrent Allocs are served from it.
	for i := 0; i < 2*goroutines; i++ {
		p.Free(p.Alloc(size))
	}

	held := make(chan []byte, goroutines)
	start := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		go func() {
			<-start
			held <- p.Alloc(size)
		}()
	}
	close(start)

	// Collect every buffer before recycling any, so all goroutines hold
	// their buffer at the same time.
	bufs := make([][]byte, 0, goroutines)
	for g := 0; g < goroutines; g++ {
		bufs = append(bufs, <-held)
	}

	seen := make(map[*byte]bool, goroutines)
	for _, buf := range bufs {
		ptr := &buf[0]
		if seen[ptr] {
			t.Error("two concurrent Alloc calls returned the same backing array")
		}
		seen[ptr] = true
	}
	for _, buf := range bufs {
		p.Free(buf)
	}
}

// TestPoolAllocatorArenaCarveAndFallback verifies the arena fast path:
// with an arena too small for the working set, allocations keep
// succeeding — the arena is bump-carved until exhausted, then the pool
// falls back to dynamic blocks, and Free recycles both kinds.
func TestPoolAllocatorArenaCarveAndFallback(t *testing.T) {
	// 2 KiB arena: exactly two 1 KiB-class blocks.
	p := NewPoolAllocator(2 << 10)

	first := p.Alloc(512)
	second := p.Alloc(512)
	if &first[0] == &second[0] {
		t.Fatal("two arena blocks share a backing array")
	}

	// The arena is now exhausted; the third block is dynamic but still a
	// valid, recyclable 1 KiB-class buffer.
	third := p.Alloc(512)
	if len(third) != 512 || cap(third) != 1<<minClassShift {
		t.Fatalf("fallback block len = %d, cap = %d, want 512 / %d",
			len(third), cap(third), 1<<minClassShift)
	}

	// Free all three, then re-alloc: the free lists serve them back.
	p.Free(first)
	p.Free(second)
	p.Free(third)
	for i := 0; i < 3; i++ {
		buf := p.Alloc(512)
		if len(buf) != 512 {
			t.Fatalf("recycled alloc len = %d, want 512", len(buf))
		}
		p.Free(buf)
	}
}

// TestPoolAllocatorOversizedRequest: beyond MaxPooledBufferSize the
// request allocates dynamically with the exact requested capacity, and
// Free never pools it.
func TestPoolAllocatorOversizedRequest(t *testing.T) {
	p := NewPoolAllocator(DefaultArenaSize)
	buf := p.Alloc(MaxPooledBufferSize + 1)
	if len(buf) != MaxPooledBufferSize+1 || cap(buf) != MaxPooledBufferSize+1 {
		t.Errorf("len = %d, cap = %d, want %d exactly",
			len(buf), cap(buf), MaxPooledBufferSize+1)
	}
	p.Free(buf)
}

// TestDefaultPoolAPI checks the package-level convenience API: pooled
// class-sized buffers come back, and PutBuffer feeds the next GetBuffer
// of the shared default pool.
func TestDefaultPoolAPI(t *testing.T) {
	buf := GetBuffer(100)
	if len(buf) != 100 || cap(buf) != 1<<minClassShift {
		t.Fatalf("len = %d, cap = %d, want 100 / %d", len(buf), cap(buf), 1<<minClassShift)
	}
	base := &buf[0]
	PutBuffer(buf)

	// LIFO: the block just returned must be the next one served.
	got := GetBuffer(50)
	if len(got) != 50 {
		t.Fatalf("len = %d, want 50", len(got))
	}
	if &got[0] != base {
		t.Error("PutBuffer did not recycle into GetBuffer")
	}
	PutBuffer(got)
}

// TestNewPoolAllocatorLazyDefault: a non-positive arena size defers to
// the lazy DefaultArenaSize; the pool still serves and recycles.
func TestNewPoolAllocatorLazyDefault(t *testing.T) {
	p := NewPoolAllocator(0)
	buf := p.Alloc(100)
	if cap(buf) != 1<<minClassShift {
		t.Fatalf("cap = %d, want the 1 KiB class", cap(buf))
	}
	p.Free(buf)
	buf = p.Alloc(100)
	if len(buf) != 100 {
		t.Fatalf("recycled alloc len = %d, want 100", len(buf))
	}
	p.Free(buf)
}
