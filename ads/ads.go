package ads

import "fmt"

// ADS command IDs, per the TwinCAT 3 ADS documentation.
const (
	CmdInvalid            = 0x0000
	CmdReadDeviceInfo     = 0x0001
	CmdRead               = 0x0002
	CmdWrite              = 0x0003
	CmdReadState          = 0x0004
	CmdWriteControl       = 0x0005
	CmdAddNotification    = 0x0006
	CmdDeleteNotification = 0x0007
	CmdNotification       = 0x0008 // server push
	CmdReadWrite          = 0x0009
)

// AdsTransMode is the transmission mode of a device notification. This stack
// supports the server-driven modes only; client-driven modes are rejected at
// registration.
type AdsTransMode uint32

const (
	AdsTransNoTrans     AdsTransMode = 0 // register, but never send anything
	AdsTransClientCycle AdsTransMode = 1 // client-driven: not supported
	AdsTransClient1Req  AdsTransMode = 2 // client-driven: not supported
	AdsTransServerCycle AdsTransMode = 3 // server sends a sample every cycle time
	AdsTransServerOnCha AdsTransMode = 4 // server sends a sample on value change
)

type ADSState uint16

const (
	STATE_INVALID      ADSState = 0
	STATE_IDLE         ADSState = 1
	STATE_RESET        ADSState = 2
	STATE_INIT         ADSState = 3
	STATE_START        ADSState = 4
	STATE_RUN          ADSState = 5
	STATE_STOP         ADSState = 6
	STATE_SAVECFG      ADSState = 7
	STATE_LOADCFG      ADSState = 8
	STATE_POWERFAILURE ADSState = 9
	STATE_POWERGOOD    ADSState = 10
	STATE_ERROR        ADSState = 11
	STATE_SHUTDOWN     ADSState = 12
	STATE_SUSPEND      ADSState = 13
	STATE_RESUME       ADSState = 14
	STATE_CONFIG       ADSState = 15 // system is in config mode
	STATE_RECONFIG     ADSState = 16 // system should restart in config mode
	STATE_MAXSTATES    ADSState = 17
)

// ADS reserved index groups for symbol access (the ADSIGRP_SYM* family):
// address a variable by name instead of by raw index group/offset.

type IndexGroup uint32

const (
	// PLC memory access
	IndexGroupPlcRWMX IndexGroup = 16416
	IndexGroupPlcRWMB IndexGroup = 16416
	IndexGroupPlcRWRB IndexGroup = 16432
	IndexGroupPlcRWDB IndexGroup = 16448

	// Symbol access
	IndexGroupSymbolTable          IndexGroup = 0xF000
	IndexGroupSymbolName           IndexGroup = 0xF001
	IndexGroupSymbolValue          IndexGroup = 0xF002
	IndexGroupSymbolHandleByName   IndexGroup = 0xF003
	IndexGroupSymbolValueByName    IndexGroup = 0xF004
	IndexGroupSymbolValueByHandle  IndexGroup = 0xF005
	IndexGroupSymbolReleaseHandle  IndexGroup = 0xF006
	IndexGroupSymbolInfoByName     IndexGroup = 0xF007
	IndexGroupSymbolVersion        IndexGroup = 0xF008
	IndexGroupSymbolInfoByNameEx   IndexGroup = 0xF009
	IndexGroupSymbolDownload       IndexGroup = 0xF00A
	IndexGroupSymbolUpload         IndexGroup = 0xF00B
	IndexGroupSymbolUploadInfo     IndexGroup = 0xF00C
	IndexGroupSymbolDownload2      IndexGroup = 0xF00D
	IndexGroupSymbolDataTypeUpload IndexGroup = 0xF00E
	IndexGroupSymbolUploadInfo2    IndexGroup = 0xF00F
	IndexGroupSymbolNote           IndexGroup = 0xF010

	// I/O image access
	IndexGroupIOImageRWIB    IndexGroup = 61472
	IndexGroupIOImageRWIX    IndexGroup = 61473
	IndexGroupIOImageRWOB    IndexGroup = 61488
	IndexGroupIOImageRWOX    IndexGroup = 61489
	IndexGroupIOImageClearI  IndexGroup = 61504
	IndexGroupIOImageClearO  IndexGroup = 61520

	// Device data
	IndexGroupDeviceData IndexGroup = 0xF100
)

