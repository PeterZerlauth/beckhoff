package ams

import (
	"testing"
)

func TestGetBufferClasses(t *testing.T) {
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

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := GetBuffer(tt.size)
			if len(buf) != tt.size {
				t.Fatalf("len = %d, want %d", len(buf), tt.size)
			}
			if !tt.pooled {
				if cap(buf) != tt.size {
					t.Errorf("cap = %d, want the exact requested %d (not pooled)", cap(buf), tt.size)
				}
				PutBuffer(buf) // must be a no-op for oversized buffers
				return
			}
			if cap(buf) != tt.wantCap {
				t.Errorf("cap = %d, want class size %d", cap(buf), tt.wantCap)
			}
			if cap(buf) < tt.size {
				t.Fatalf("cap %d < requested %d", cap(buf), tt.size)
			}
			PutBuffer(buf)
		})
	}
}

func TestGetBufferSmallRequests(t *testing.T) {
	// Zero and negative requests clamp to a 1-byte buffer in the smallest
	// class — never a panic, never an out-of-pool allocation.
	for _, size := range []int{0, -5} {
		buf := GetBuffer(size)
		if len(buf) != 1 {
			t.Fatalf("GetBuffer(%d) len = %d, want 1", size, len(buf))
		}
		if cap(buf) != 1<<minClassShift {
			t.Errorf("GetBuffer(%d) cap = %d, want the 1 KiB class", size, cap(buf))
		}
		buf[0] = 7
		PutBuffer(buf) // recycling itself is covered by TestPutBufferRecycles
	}
}

func TestPutBufferRecycles(t *testing.T) {
	buf := GetBuffer(100)
	base := &buf[0]
	PutBuffer(buf)

	// A single Put->Get round trip can miss even without a bug: the race
	// detector deliberately drops a fraction of sync.Pool.Put calls to
	// surface wrong recycling assumptions, and a GC may clear the pool at
	// any time. Retry instead — each miss re-Puts the buffer just obtained,
	// so with independent per-Put drops the miss probability decays
	// geometrically (4^-attempts) and a GC clear is recovered from at once.
	for attempt := 0; attempt < 50; attempt++ {
		got := GetBuffer(50)
		if len(got) != 50 {
			t.Fatalf("len = %d, want 50", len(got))
		}
		recycled := &got[0] == base
		PutBuffer(got) // hand it back for the next attempt
		if recycled {
			return // the pool served the buffer back
		}
		base = &got[0]
	}
	t.Error("GetBuffer did not recycle the pooled buffer in 50 attempts")
}

func TestPutBufferDropsForeignCapacities(t *testing.T) {
	// A buffer with a capacity that is not a size class must not enter a
	// pool: a later Get of that class would otherwise hand out a buffer
	// smaller than its class size.
	foreign := make([]byte, 1500) // cap 1500, not a power of two
	PutBuffer(foreign)

	// The 2 KiB class must still serve exact 2 KiB buffers only.
	buf := GetBuffer(1500)
	if cap(buf) != 2<<minClassShift {
		t.Errorf("cap = %d, want 2 KiB class", cap(buf))
	}
	PutBuffer(buf)

	// Oversized and tiny buffers are dropped, never pooled.
	PutBuffer(make([]byte, MaxPooledBufferSize+1))
	PutBuffer(make([]byte, 0))
}

func TestGetBufferZeroAllocsSteadyState(t *testing.T) {
	// Warm the pool, then measure: once a buffer of a size class is back in
	// the pool, Get/Put of that size must not allocate.
	PutBuffer(GetBuffer(100))

	allocs := testing.AllocsPerRun(1000, func() {
		b := GetBuffer(100)
		PutBuffer(b)
	})
	if allocs != 0 {
		t.Errorf("steady-state Get/Put allocated %.2f times per run, want 0", allocs)
	}
}

func TestGetBufferConcurrent(t *testing.T) {
	// Hammer the pool from several goroutines: every buffer handed out must
	// be usable and every Put must keep it recyclable (no double-use panic,
	// no corrupted capacity).
	const goroutines, iters = 8, 500
	done := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < iters; i++ {
				buf := GetBuffer(100 + i%1000)
				buf[0] = byte(i)
				PutBuffer(buf)
			}
		}()
	}
	for g := 0; g < goroutines; g++ {
		<-done
	}
}
