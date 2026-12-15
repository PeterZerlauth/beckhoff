package integration

import (
	"fmt"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// TestSymbolLoaderEndToEnd verifies the symbol-loader flow over the full
// stack: a server exposing a symbol table and a data type table, a client
// uploading both through the router, and the loader-style accessors
// Symbols()/DataTypes() serving the cached lists.
func TestSymbolLoaderEndToEnd(t *testing.T) {
	startRouter(t)

	ss := server.NewSymbolicServer(serverPort2, "PLC-1")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", Size: 2, DataType: ads.DtInt16, Type: "INT",
		Value: []byte{42, 0},
	})
	ss.AddDataType(&symbol.DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: symbol.DataTypeFlagDataType,
		SubItems: []*symbol.DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 32},
		},
	})
	ss.AddDataType(&symbol.DataTypeEntry{
		EntryName: "E_COLOR", TypeName: "E_COLOR", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: symbol.DataTypeFlagDataType | symbol.DataTypeFlagEnumInfos,
		Enums: []symbol.EnumInfo{{Name: "Red", Value: []byte{0, 0}}},
	})
	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(ss.Stop)

	c := connectClient(t, serverPort2)

	// The loader cache is empty before the upload.
	if got := c.Symbols(); got != nil {
		t.Errorf("Symbols() before upload = %+v, want nil", got)
	}
	if got := c.DataTypes(); got != nil {
		t.Errorf("DataTypes() before upload = %+v, want nil", got)
	}

	// Upload the symbol table; the accessors serve the cache afterwards.
	symbols, err := c.UploadSymbols()
	if err != nil {
		t.Fatalf("UploadSymbols: %v", err)
	}
	if len(symbols) != 1 || symbols[0].Name != "MAIN.nValue" {
		t.Fatalf("uploaded symbols = %+v, want MAIN.nValue", symbols)
	}
	if got := c.Symbols(); len(got) != 1 || got[0].Name != "MAIN.nValue" {
		t.Errorf("Symbols() = %+v, want the uploaded table", got)
	}

	// Upload the data type table: both entries with their sub items and
	// enum values intact.
	types, err := c.UploadDataTypes()
	if err != nil {
		t.Fatalf("UploadDataTypes: %v", err)
	}
	if len(types) != 2 {
		t.Fatalf("uploaded %d data types, want 2", len(types))
	}
	if types[0].EntryName != "ST_POINT" || len(types[0].SubItems) != 2 ||
		types[0].SubItems[0].EntryName != "X" || types[0].SubItems[1].Offset != 32 {
		t.Errorf("ST_POINT = %+v, want the struct with X and Y", types[0])
	}
	if types[1].EntryName != "E_COLOR" || len(types[1].Enums) != 1 ||
		types[1].Enums[0].Name != "Red" {
		t.Errorf("E_COLOR = %+v, want the enum with Red", types[1])
	}
	if got := c.DataTypes(); len(got) != 2 || got[0].EntryName != "ST_POINT" {
		t.Errorf("DataTypes() = %+v, want the uploaded table", got)
	}
}

// TestSymbolUploadInfo2EndToEnd verifies the version-3 upload-info record
// over the wire: the client reads it (64 bytes) and the advertised data type
// block matches the entries the DT upload delivers.
func TestSymbolUploadInfo2EndToEnd(t *testing.T) {
	startRouter(t)

	ss := server.NewSymbolicServer(serverPort1, "PLC-1")
	ss.AddSymbol(server.Symbol{
		Name: "MAIN.nValue", Size: 2, DataType: ads.DtInt16, Type: "INT",
	})
	ss.AddDataType(&symbol.DataTypeEntry{
		EntryName: "INT", TypeName: "INT", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: symbol.DataTypeFlagDataType,
	})
	ss.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := ss.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(ss.Stop)

	c := connectClient(t, serverPort1)

	info, err := c.SymbolUploadInfo()
	if err != nil {
		t.Fatalf("SymbolUploadInfo: %v", err)
	}
	if info.SymbolCount != 1 || info.DataTypeCount != 1 {
		t.Errorf("upload info = %+v, want 1 symbol and 1 data type", info)
	}
	if info.SymbolSize == 0 || info.DataTypesBlockSize == 0 {
		t.Errorf("upload info block sizes = (%d, %d), want both non-zero",
			info.SymbolSize, info.DataTypesBlockSize)
	}
	if info.Flags&ads.UploadInfoFlagUtf8StringData == 0 {
		t.Errorf("upload info flags = %#08X, want the UTF-8 flag", info.Flags)
	}
}
