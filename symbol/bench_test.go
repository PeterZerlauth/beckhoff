package symbol

import (
	"fmt"
	"strings"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
)

// BenchmarkEncodeString measures the ANSI string encode path for a typical
// STRING(255) symbol with an 80-character value.
func BenchmarkEncodeString(b *testing.B) {
	value := strings.Repeat("x", 80)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EncodeString(ads.DtString, value, 256); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEncodeWString measures the UTF-16LE encode path for a typical
// WSTRING(80) symbol — the 162-byte wire size (2*80+2) — with an
// 80-character value; the A9 any-string write path.
func BenchmarkEncodeWString(b *testing.B) {
	value := strings.Repeat("x", 80)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := EncodeWString(value, 162); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDecodeWString measures the UTF-16LE decode path for a full
// WSTRING(80) buffer (80 code units, no early NUL).
func BenchmarkDecodeWString(b *testing.B) {
	buf := make([]byte, 162)
	for i := 0; i+1 < len(buf); i += 2 {
		buf[i] = 'x'
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if DecodeWString(buf) == "" {
			b.Fatal("empty decode")
		}
	}
}

// benchSymbols builds a realistic symbol table of n symbols with mixed data
// types — the shape a PLC program's GVL/PRG variables come in.
func benchSymbols(n int) []Symbol {
	types := []struct {
		dt   ads.DataType
		name string
		size uint32
	}{
		{ads.DtInt16, "INT", 2},
		{ads.DtUInt32, "UDINT", 4},
		{ads.DtReal32, "REAL", 4},
		{ads.DtBit, "BOOL", 0},
		{ads.DtString, "STRING", 34},
		{ads.DtWString, "WSTRING", 66},
	}
	syms := make([]Symbol, n)
	for i := range syms {
		t := types[i%len(types)]
		syms[i] = Symbol{
			Name:        fmt.Sprintf("MAIN.gvl%d.v%d", i/10, i),
			IndexGroup:  1,
			IndexOffset: uint32(i * 8),
			Size:        t.size,
			DataType:    t.dt,
			Type:        t.name,
		}
	}
	return syms
}

// BenchmarkBuildEntries measures the symbol-table upload blob construction
// for a 100-symbol table.
func BenchmarkBuildEntries(b *testing.B) {
	syms := benchSymbols(100)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BuildEntries(syms)
	}
}

// BenchmarkParseEntries measures the symbol-table upload blob parse for a
// 100-symbol table — the client-side symbol discovery path.
func BenchmarkParseEntries(b *testing.B) {
	blob := BuildEntries(benchSymbols(100))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseEntries(blob); err != nil {
			b.Fatal(err)
		}
	}
}
