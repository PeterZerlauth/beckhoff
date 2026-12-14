package ads

// ADS command IDs, as defined in the TwinCAT 3 ADS documentation. The
// notification commands are named after their official counterparts:
// AddDeviceNotification (0x0006), DeleteDeviceNotification (0x0007) and
// DeviceNotification (0x0008).
const (
	CmdInvalid            = 0x0000
	CmdReadDeviceInfo     = 0x0001
	CmdRead               = 0x0002
	CmdWrite              = 0x0003
	CmdReadState          = 0x0004
	CmdWriteControl       = 0x0005
	CmdAddNotification    = 0x0006 // ADS Add Device Notification
	CmdDeleteNotification = 0x0007 // ADS Delete Device Notification
	CmdNotification       = 0x0008 // ADS Device Notification (server push)
	CmdReadWrite          = 0x0009
)

// AdsTransMode is the transmission mode of a device notification
// (ADSTRANSMODE in the ADS DLL). Only the server-driven modes are
// supported by the server in this module; the client-driven modes are
// rejected at registration.
type AdsTransMode uint32

const (
	AdsTransNoTrans     AdsTransMode = 0 // register, but never send anything
	AdsTransClientCycle AdsTransMode = 1 // client-driven: not supported
	AdsTransClient1Req  AdsTransMode = 2 // client-driven: not supported
	AdsTransServerCycle AdsTransMode = 3 // server sends a sample every cycle time
	AdsTransServerOnCha AdsTransMode = 4 // server sends a sample on value change
)

// ErrorCode holds the official ADS error codes, named exactly like the
// Beckhoff.TwinCAT.Ads AdsErrorCode enum so errors line up with TwinCAT
// tooling. Beware the naming surprises: 0x0705 is DeviceInvalidSize (not
// "invalid parameter"), 0x070C is DeviceNotFound, and the official
// AccessDenied (30) is a global error, not 0x0706.
type ErrorCode uint32

const (
	NoError ErrorCode = 0x0000

	// Device errors — the 0x0700 (1792, DeviceError) block.
	DeviceInvalidGroup  ErrorCode = 0x0702
	DeviceInvalidOffset ErrorCode = 0x0703
	DeviceInvalidSize   ErrorCode = 0x0705
	DeviceInvalidData   ErrorCode = 0x0706
	DeviceNotReady      ErrorCode = 0x0707
	DeviceBusy          ErrorCode = 0x0708
	DeviceNotFound      ErrorCode = 0x070C

	// Symbol errors.
	DeviceSymbolNotFound ErrorCode = 0x0710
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
