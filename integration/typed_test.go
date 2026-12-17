package integration

import (
	"encoding/binary"
	"fmt"
	"math"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// pointGo is the Go-side struct shape of the uploaded ST_POINT type; the
// typed read reshapes the dynamic map[string]any into it.
type pointGo struct {
	X float32
	Y float32
}

func float32Bytes(f float32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, math.Float32bits(f))
	return b
}

// TestTypedValuesEndToEnd verifies the typed-value codec over the full
// stack: a server exposing struct, array and enum data types next to their
// symbols, a client uploading the data type table, and the typed API
// (ReadValue/ReadValueAs/WriteValue) round-tripping dynamic Go values —
// plus the raw fallback for symbols whose type is not in the table.
func TestTypedValuesEndToEnd(t *testing.T) {
	startRouter(t)

	ss := server.NewSymbolicServer(serverPort2, "PLC-1")

	// ST_POINT { X : REAL; Y : REAL } — members at byte offsets 0 and 4.
	point := &symbol.DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: symbol.DataTypeFlagDataType,
		SubItems: []*symbol.DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 4},
		},
	}
	// ARRAY[0..1] OF ST_POINT — the element type resolves by name.
	points := &symbol.DataTypeEntry{
		EntryName: "ARRAY[0..1] OF ST_POINT", TypeName: "ST_POINT",
		BaseTypeID: ads.DtBigType, Size: 16, Flags: symbol.DataTypeFlagDataType,
		ArrayDim:   1,
		ArrayInfos: []symbol.ArrayInfo{{LowerBound: 0, Elements: 2}},
	}
	// E_LEVEL : INT (Off = 0, On = 1).
	level := &symbol.DataTypeEntry{
		EntryName: "E_LEVEL", TypeName: "INT", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: symbol.DataTypeFlagDataType | symbol.DataTypeFlagEnumInfos,
		Enums: []symbol.EnumInfo{
			{Name: "Off", Value: []byte{0, 0}},
			{Name: "On", Value: []byte{1, 0}},
		},
	}
	ss.AddDataType(point)
	ss.AddDataType(points)
	ss.AddDataType(level)

	// The symbol values alias these buffers: server writes are visible here.
	pointValue := make([]byte, 8)
	copy(pointValue, float32Bytes(1.5))
	copy(pointValue[4:], float32Bytes(-2.5))
	pointsValue := make([]byte, 16)
	copy(pointsValue[0:8], float32Bytes(0.5))
	copy(pointsValue[8:16], float32Bytes(7.25))
	levelValue := []byte{1, 0} // On

	ss.AddSymbol(server.Symbol{
		Name: "MAIN.point", Size: 8, DataType: ads.DtBigType, Type: "ST_POINT",
		Value: pointValue,
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.points", Size: 16, DataType: ads.DtBigType, Type: "ARRAY[0..1] OF ST_POINT",
		Value: pointsValue,
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.level", Size: 2, DataType: ads.DtInt16, Type: "E_LEVEL",
		Value: levelValue,
	})
	// A primitive symbol and a complex symbol whose type is not uploaded:
	// both exercise the raw/primitive fallback.
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nInt", Size: 2, DataType: ads.DtInt16, Type: "INT",
		Value: []byte{42, 0},
	})
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.blob", Size: 4, DataType: ads.DtBigType, Type: "ST_UNKNOWN",
		Value: []byte{9, 8, 7, 6},
	})

	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(ss.Stop)

	c := connectClient(t, serverPort2)

	t.Run("upload", func(t *testing.T) {
		if _, err := c.UploadDataTypes(); err != nil {
			t.Fatalf("UploadDataTypes: %v", err)
		}
		if got := len(c.DataTypes()); got != 3 {
			t.Fatalf("DataTypes() = %d entries, want 3", got)
		}
	})

	t.Run("struct read decodes dynamically", func(t *testing.T) {
		v, err := c.ReadValueByName("MAIN.point")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		gotMap, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("ReadValue = %T, want map[string]any", v)
		}
		if gotMap["X"] != float32(1.5) || gotMap["Y"] != float32(-2.5) {
			t.Errorf("ReadValue = %#v, want X=1.5 Y=-2.5", gotMap)
		}
	})

	t.Run("struct read reshapes into the Go type", func(t *testing.T) {
		info, err := c.SymbolInfoByName("MAIN.point")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		p, err := client.ReadValueAs[pointGo](c, info)
		if err != nil {
			t.Fatalf("ReadValueAs: %v", err)
		}
		if p.X != 1.5 || p.Y != -2.5 {
			t.Errorf("ReadValueAs = %+v, want {1.5 -2.5}", p)
		}
	})

	t.Run("handle-based value is typed too", func(t *testing.T) {
		sym, err := c.NewSymbol("MAIN.point")
		if err != nil {
			t.Fatalf("NewSymbol: %v", err)
		}
		defer sym.Release()
		v, err := sym.Value()
		if err != nil {
			t.Fatalf("Symbol.Value: %v", err)
		}
		gotMap, ok := v.(map[string]any)
		if !ok || gotMap["X"] != float32(1.5) {
			t.Errorf("Symbol.Value = %#v, want the typed map", v)
		}
	})

	t.Run("struct write encodes the wire layout", func(t *testing.T) {
		err := c.WriteValueByName("MAIN.point", pointGo{X: 3.0, Y: -4.0})
		if err != nil {
			t.Fatalf("WriteValueByName: %v", err)
		}
		// The server's value buffer now carries the new wire bytes.
		want := append(float32Bytes(3.0), float32Bytes(-4.0)...)
		if len(pointValue) != len(want) {
			t.Fatalf("server value = %x, want %x", pointValue, want)
		}
		for i := range want {
			if pointValue[i] != want[i] {
				t.Fatalf("server value = %x, want %x", pointValue, want)
			}
		}
		// And reads it back typed.
		p, err := client.ReadValueByNameAs[pointGo](c, "MAIN.point")
		if err != nil {
			t.Fatalf("ReadValueByNameAs: %v", err)
		}
		if p.X != 3.0 || p.Y != -4.0 {
			t.Errorf("round trip = %+v, want {3 -4}", p)
		}
	})

	t.Run("generic write wrappers", func(t *testing.T) {
		// WriteValueAs[pointGo] with a resolved SymbolInfo.
		info, err := c.SymbolInfoByName("MAIN.point")
		if err != nil {
			t.Fatalf("SymbolInfoByName: %v", err)
		}
		if err := client.WriteValueAs[pointGo](c, info, pointGo{X: 6.5, Y: -7.5}); err != nil {
			t.Fatalf("WriteValueAs: %v", err)
		}
		p, err := client.ReadValueByNameAs[pointGo](c, "MAIN.point")
		if err != nil {
			t.Fatalf("ReadValueByNameAs: %v", err)
		}
		if p.X != 6.5 || p.Y != -7.5 {
			t.Errorf("WriteValueAs round trip = %+v, want {6.5 -7.5}", p)
		}

		// WriteValueByNameAs[pointGo] resolving the name itself.
		if err := client.WriteValueByNameAs[pointGo](c, "MAIN.point", pointGo{X: 1.25, Y: 2.75}); err != nil {
			t.Fatalf("WriteValueByNameAs: %v", err)
		}
		p, err = client.ReadValueByNameAs[pointGo](c, "MAIN.point")
		if err != nil {
			t.Fatalf("ReadValueByNameAs: %v", err)
		}
		if p.X != 1.25 || p.Y != 2.75 {
			t.Errorf("WriteValueByNameAs round trip = %+v, want {1.25 2.75}", p)
		}
	})

	t.Run("array read and write", func(t *testing.T) {
		v, err := c.ReadValueByName("MAIN.points")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		arr, ok := v.([]any)
		if !ok || len(arr) != 2 {
			t.Fatalf("ReadValue = %T (len %d), want []any of 2", v, len(arr))
		}
		first, ok := arr[0].(map[string]any)
		if !ok || first["X"] != float32(0.5) || first["Y"] != float32(0) {
			t.Errorf("array[0] = %#v, want X=0.5 Y=0", arr[0])
		}

		// Write nested slices through the typed API.
		err = c.WriteValueByName("MAIN.points", []any{
			map[string]any{"X": float32(-1.0), "Y": float32(2.0)},
			map[string]any{"X": float32(0.0), "Y": float32(0.0)},
		})
		if err != nil {
			t.Fatalf("WriteValueByName: %v", err)
		}
		want := append(append(float32Bytes(-1.0), float32Bytes(2.0)...),
			append(float32Bytes(0.0), float32Bytes(0.0)...)...)
		for i := range want {
			if pointsValue[i] != want[i] {
				t.Fatalf("server value = %x, want %x", pointsValue, want)
			}
		}
	})

	t.Run("enum decodes to the base integer and writes by name", func(t *testing.T) {
		v, err := c.ReadValueByName("MAIN.level")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		if v != int16(1) {
			t.Errorf("ReadValue = %#v, want int16(1)", v)
		}

		if err := c.WriteValueByName("MAIN.level", "Off"); err != nil {
			t.Fatalf("WriteValueByName: %v", err)
		}
		if levelValue[0] != 0 || levelValue[1] != 0 {
			t.Errorf("server value = %x, want 00 00 (Off)", levelValue)
		}

		if err := c.WriteValueByName("MAIN.level", int16(1)); err != nil {
			t.Fatalf("WriteValueByName: %v", err)
		}
		if levelValue[0] != 1 || levelValue[1] != 0 {
			t.Errorf("server value = %x, want 01 00 (On)", levelValue)
		}
	})

	t.Run("primitive and unknown types fall back", func(t *testing.T) {
		// A primitive symbol encodes through its DataType without a table
		// entry.
		if err := c.WriteValueByName("MAIN.nInt", int16(9)); err != nil {
			t.Fatalf("WriteValueByName: %v", err)
		}
		v, err := c.ReadValueByName("MAIN.nInt")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		if v != int16(9) {
			t.Errorf("ReadValue = %#v, want int16(9)", v)
		}

		// A complex symbol whose type is not in the table keeps the raw
		// byte fallback.
		blob, err := c.ReadValueByName("MAIN.blob")
		if err != nil {
			t.Fatalf("ReadValueByName: %v", err)
		}
		raw, ok := blob.([]byte)
		if !ok {
			t.Fatalf("ReadValue = %T, want the raw []byte fallback", blob)
		}
		if len(raw) != 4 || raw[0] != 9 || raw[3] != 6 {
			t.Errorf("ReadValue = %x, want 09 08 07 06", raw)
		}
	})
}
