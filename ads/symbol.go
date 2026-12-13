package ads

// ADS reserved index groups for symbol handling. These are the
// ADSIGRP_SYM* index groups from the Beckhoff ADS specification
// (AdsDef.h / TwinCAT.Ads IndexGroupSymbolAccess). Symbol access lets a
// client address a variable by name instead of by raw index group/offset.
//
// The subset relevant to name-based access:
//
//   - IgrpSymHandleByName: ReadWrite, write the NUL-terminated symbol name,
//     read back a uint32 symbol handle.
//   - IgrpSymValueByHandle: Read/Write with indexOffset = the symbol handle.
//   - IgrpSymReleaseHandle: Write, send the handle to release it.
//   - IgrpSymInfoByNameEx: ReadWrite, write the name, read back an
//     AdsSymbolEntry (header + name/type/comment strings).
const (
	IgrpSymTab           uint32 = 0xF000
	IgrpSymName          uint32 = 0xF001
	IgrpSymVal           uint32 = 0xF002
	IgrpSymHandleByName  uint32 = 0xF003
	IgrpSymValueByName   uint32 = 0xF004
	IgrpSymValueByHandle uint32 = 0xF005
	IgrpSymReleaseHandle uint32 = 0xF006
	IgrpSymInfoByName    uint32 = 0xF007
	IgrpSymVersion       uint32 = 0xF008
	IgrpSymInfoByNameEx  uint32 = 0xF009

	IgrpSymDownload    uint32 = 0xF00A
	IgrpSymUpload      uint32 = 0xF00B
	IgrpSymUploadInfo  uint32 = 0xF00C
	IgrpSymDownload2   uint32 = 0xF00D
	IgrpSymDtUpload    uint32 = 0xF00E
	IgrpSymUploadInfo2 uint32 = 0xF00F
	IgrpSymNote        uint32 = 0xF010
)

// DataType is an ADS data type identifier (the AdsDataTypeId / ADST_* values
// used in the dataType field of an AdsSymbolEntry).
type DataType uint32

// The values are the official AdsDataTypeId (ADST_*) encoding carried in the
// AdsSymbolEntry.dataType field. The IEC 61131-3 / TwinCAT type that maps to
// each value is noted; several IEC types share one ADST value (e.g. USINT and
// BYTE are both ADST_UINT8) — the symbol's Type string carries the exact name.
const (
	DtVoid    DataType = 0  // ADST_VOID
	DtInt16   DataType = 2  // ADST_INT16   — INT
	DtInt32   DataType = 3  // ADST_INT32   — DINT
	DtReal32  DataType = 4  // ADST_REAL32  — REAL
	DtReal64  DataType = 5  // ADST_REAL64  — LREAL
	DtInt8    DataType = 16 // ADST_INT8    — SINT
	DtUInt8   DataType = 17 // ADST_UINT8   — USINT / BYTE
	DtUInt16  DataType = 18 // ADST_UINT16  — UINT / WORD
	DtUInt32  DataType = 19 // ADST_UINT32  — UDINT / DWORD
	DtInt64   DataType = 20 // ADST_INT64   — LINT
	DtUInt64  DataType = 21 // ADST_UINT64  — ULINT / LWORD
	DtString  DataType = 30 // ADST_STRING  — STRING
	DtWString DataType = 31 // ADST_WSTRING — WSTRING
	DtReal80  DataType = 32 // ADST_REAL80
	DtBit     DataType = 33 // ADST_BIT     — BOOL / BIT
	DtBigType DataType = 65 // ADST_BIGTYPE — structured / blob type
)

// Symbol flags (ADSSYMBOLFLAG_*), stored in the flags field of an
// AdsSymbolEntry.
const (
	SymbolFlagPersistent    uint32 = 1 << 0 // ADSSYMBOLFLAG_PERSISTENT
	SymbolFlagBitValue      uint32 = 1 << 1 // ADSSYMBOLFLAG_BITVALUE
	SymbolFlagReferenceTo   uint32 = 1 << 2 // ADSSYMBOLFLAG_REFERENCETO
	SymbolFlagTypeGUID      uint32 = 1 << 3 // ADSSYMBOLFLAG_TYPEGUID
	SymbolFlagTcComIfacePtr uint32 = 1 << 4 // ADSSYMBOLFLAG_TCCOMIFACEPTR
	SymbolFlagReadOnly      uint32 = 1 << 5 // ADSSYMBOLFLAG_READONLY
)

// SymbolEntryHeaderSize is the size of the fixed AdsSymbolEntry header that
// precedes the NUL-terminated name, type and comment strings:
//
//	uint32 entryLength;  // total length of the complete entry
//	uint32 indexGroup;
//	uint32 indexOffset;
//	uint32 size;        // in bytes (0 = bit)
//	uint32 dataType;    // AdsDataTypeId
//	uint32 flags;       // ADSSYMBOLFLAG_*
//	uint16 nameLength;  // excluding the NUL terminator
//	uint16 typeLength;  // excluding the NUL terminator
//	uint16 commentLength; // excluding the NUL terminator
const SymbolEntryHeaderSize = 30
