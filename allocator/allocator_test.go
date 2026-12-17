package allocator

import (
	"sync"
	"testing"
	"unsafe"
)

func TestAllocate(t *testing.T) {
	pool := NewAllocator(1024000)

	buf := pool.Allocate(512)

	if len(buf) != 512 {
		t.Fatalf("expected 512 bytes, got %d", len(buf))
	}

	copy(buf, []byte("hello"))

	if string(buf[:5]) != "hello" {
		t.Fatal("buffer contents incorrect")
	}

	if pool.Used() < 512 {
		t.Fatal("arena usage was not updated")
	}
}

func TestLargeAllocation(t *testing.T) {
	pool := NewAllocator(1024000)

	buf := pool.Allocate(1000000)

	if len(buf) != 1000000 {
		t.Fatalf("expected 1000000 bytes, got %d", len(buf))
	}

	if pool.Used() != 0 {
		t.Fatal("large allocation should bypass arena")
	}
}

func TestArenaExhaustion(t *testing.T) {
	pool := NewAllocator(1024)

	first := pool.Allocate(1024)

	if len(first) != 1024 {
		t.Fatal("first allocation failed")
	}

	used := pool.Used()

	second := pool.Allocate(512)

	if len(second) != 512 {
		t.Fatal("heap fallback failed")
	}

	if pool.Used() != used {
		t.Fatal("heap fallback should not consume arena")
	}
}

func TestReset(t *testing.T) {
	pool := NewAllocator(4096)

	first := pool.Allocate(512)

	if pool.Used() == 0 {
		t.Fatal("expected arena usage")
	}

	pool.Reset()

	if pool.Used() != 0 {
		t.Fatal("reset did not reclaim arena")
	}

	second := pool.Allocate(512)

	if &first[0] != &second[0] {
		t.Fatal("expected arena memory to be reused")
	}
}

func TestAlignment(t *testing.T) {
	pool := NewAllocator(4096)

	for i := 0; i < 100; i++ {
		buf := pool.Allocate(17)

		if len(buf) != 17 {
			t.Fatalf("expected 17 bytes, got %d", len(buf))
		}

		// The bump offset is always a multiple of the 1 KiB class
		// size and the runtime places the arena base 16-byte
		// aligned, so every buffer address satisfies alignment.
		if off := uintptr(unsafe.Pointer(&buf[0])) % alignment; off != 0 {
			t.Fatalf("buffer %d misaligned: address offset %d", i, off)
		}
	}
}

func TestFree(t *testing.T) {
	pool := NewAllocator(4096)

	buf := pool.Allocate(512)

	used := pool.Used()

	pool.Free(buf)

	if pool.Used() != used {
		t.Fatal("Free should not modify arena")
	}
}

func TestConcurrentAllocate(t *testing.T) {
	pool := NewAllocator(16 << 20)

	const (
		goroutines = 100
		iterations = 1000
	)

	var wg sync.WaitGroup

	for i := 0; i < goroutines; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < iterations; j++ {
				buf := pool.Allocate(128)

				if len(buf) != 128 {
					t.Errorf("unexpected buffer size: %d", len(buf))
					return
				}

				buf[0] = 1
			}
		}()
	}

	wg.Wait()
}

func TestZeroAllocation(t *testing.T) {
	pool := NewAllocator(4096)

	if buf := pool.Allocate(0); buf != nil {
		t.Fatal("expected nil for zero allocation")
	}
}

func TestNegativeAllocation(t *testing.T) {
	pool := NewAllocator(4096)

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for negative allocation")
		}
	}()

	pool.Allocate(-1)
}

func TestCapacity(t *testing.T) {
	pool := NewAllocator(4096)

	if pool.Capacity() != 4096 {
		t.Fatalf("unexpected capacity: %d", pool.Capacity())
	}

	if pool.Available() != 4096 {
		t.Fatalf("unexpected available: %d", pool.Available())
	}
}
