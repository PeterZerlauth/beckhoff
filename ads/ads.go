package ads

import "fmt"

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
// Beckhoff.TwinCAT.Ads AdsErrorCode enum (the C++ ADSERR_/ROUTERERR_/ERR_
// macros) so errors line up with TwinCAT tooling; the authoritative table is
// the "ADS return codes" page of the TwinCAT information architecture. Beware
// the naming surprises: 0x0705 is DeviceInvalidSize (not "invalid parameter"),
// 0x070C is DeviceNotFound, and the official AccessDenied (30) is a global
// error, not 0x0706.
type ErrorCode uint32

const (
	// Global error codes (0x0000...): AMS routing and stack level, produced
	// by the router and the AMS layer.
	NoError               ErrorCode = 0x0000 // ERR_NOERROR
	InternalError         ErrorCode = 0x0001 // ERR_INTERNAL
	NoRTime               ErrorCode = 0x0002 // ERR_NORTIME
	LockedMemoryError     ErrorCode = 0x0003 // ERR_ALLOCLOCKEDMEM
	MailBoxError          ErrorCode = 0x0004 // ERR_INSERTMAILBOX
	WrongHMsg             ErrorCode = 0x0005 // ERR_WRONGRECEIVEHMSG
	TargetPortNotFound    ErrorCode = 0x0006 // ERR_TARGETPORTNOTFOUND
	TargetMachineNotFound ErrorCode = 0x0007 // ERR_TARGETMACHINENOTFOUND
	UnknownCommandID      ErrorCode = 0x0008 // ERR_UNKNOWNCMDID
	BadTaskID             ErrorCode = 0x0009 // ERR_BADTASKID
	NoIO                  ErrorCode = 0x000A // ERR_NOIO
	UnknownAmsCommand     ErrorCode = 0x000B // ERR_UNKNOWNAMSCMD
	Win32Error            ErrorCode = 0x000C // ERR_WIN32ERROR
	PortNotConnected      ErrorCode = 0x000D // ERR_PORTNOTCONNECTED
	InvalidAmsLength      ErrorCode = 0x000E // ERR_INVALIDAMSLENGTH
	InvalidAmsNetID       ErrorCode = 0x000F // ERR_INVALIDAMSNETID
	LowInstallLevel       ErrorCode = 0x0010 // ERR_LOWINSTLEVEL
	NoDebug               ErrorCode = 0x0011 // ERR_NODEBUGINTAVAILABLE
	PortDisabled          ErrorCode = 0x0012 // ERR_PORTDISABLED
	PortConnected         ErrorCode = 0x0013 // ERR_PORTALREADYCONNECTED
	AmsSyncWin32Error     ErrorCode = 0x0014 // ERR_AMSSYNC_W32ERROR
	SyncTimeOut           ErrorCode = 0x0015 // ERR_AMSSYNC_TIMEOUT
	AmsSyncAmsError       ErrorCode = 0x0016 // ERR_AMSSYNC_AMSERROR
	AmsSyncNoIndexMap     ErrorCode = 0x0017 // ERR_AMSSYNC_NOINDEXINMAP
	InvalidAmsPort        ErrorCode = 0x0018 // ERR_INVALIDAMSPORT
	NoMemory              ErrorCode = 0x0019 // ERR_NOMEMORY
	TCPSendError          ErrorCode = 0x001A // ERR_TCPSEND
	HostUnreachable       ErrorCode = 0x001B // ERR_HOSTUNREACHABLE
	AmsInvalidFragment    ErrorCode = 0x001C // ERR_INVALIDAMSFRAGMENT
	TlsSendError          ErrorCode = 0x001D // ERR_TLSSEND
	AccessDenied          ErrorCode = 0x001E // ERR_ACCESSDENIED (secure ADS)

	// Router error codes (0x0500...): internal to the AMS router.
	NoLockedMemory        ErrorCode = 0x0500 // ROUTERERR_NOLOCKEDMEMORY
	ResizeMemory          ErrorCode = 0x0501 // ROUTERERR_RESIZEMEMORY
	MailboxFull           ErrorCode = 0x0502 // ROUTERERR_MAILBOXFULL
	DebugBoxFull          ErrorCode = 0x0503 // ROUTERERR_DEBUGBOXFULL
	UnknownPortType       ErrorCode = 0x0504 // ROUTERERR_UNKNOWNPORTTYPE
	RouterNotInitialized  ErrorCode = 0x0505 // ROUTERERR_NOTINITIALIZED
	PortAlreadyInUse      ErrorCode = 0x0506 // ROUTERERR_PORTALREADYINUSE
	PortNotRegistered     ErrorCode = 0x0507 // ROUTERERR_NOTREGISTERED
	NoMoreQueues          ErrorCode = 0x0508 // ROUTERERR_NOMOREQUEUES
	InvalidPort           ErrorCode = 0x0509 // ROUTERERR_INVALIDPORT
	RouterNotActive       ErrorCode = 0x050A // ROUTERERR_NOTACTIVATED
	RouterFragmentBoxFull ErrorCode = 0x050B // ROUTERERR_FRAGMENTBOXFULL
	RouterFragmentTimeout ErrorCode = 0x050C // ROUTERERR_FRAGMENTTIMEOUT
	RouterPortToBeRemoved ErrorCode = 0x050D // ROUTERERR_TOBEREMOVED

	// Device error codes (0x0700 (1792, DeviceError) ... 0x0723): returned by
	// ADS devices, i.e. servers like the ones in this module. The license
	// codes (0x0724...) and platform-specific ones are omitted as not
	// applicable.
	DeviceError                 ErrorCode = 0x0700
	DeviceServiceNotSupported   ErrorCode = 0x0701
	DeviceInvalidGroup          ErrorCode = 0x0702
	DeviceInvalidOffset         ErrorCode = 0x0703
	DeviceInvalidAccess         ErrorCode = 0x0704 // read or write not permitted
	DeviceInvalidSize           ErrorCode = 0x0705 // parameter size not correct
	DeviceInvalidData           ErrorCode = 0x0706
	DeviceNotReady              ErrorCode = 0x0707
	DeviceBusy                  ErrorCode = 0x0708
	DeviceInvalidContext        ErrorCode = 0x0709
	DeviceNoMemory              ErrorCode = 0x070A
	DeviceInvalidParam          ErrorCode = 0x070B
	DeviceNotFound              ErrorCode = 0x070C // not found (files, ...)
	DeviceSyntaxError           ErrorCode = 0x070D
	DeviceIncompatible          ErrorCode = 0x070E
	DeviceExists                ErrorCode = 0x070F
	DeviceSymbolNotFound        ErrorCode = 0x0710
	DeviceSymbolVersionInvalid  ErrorCode = 0x0711
	DeviceInvalidState          ErrorCode = 0x0712
	DeviceTransModeNotSupported ErrorCode = 0x0713
	DeviceNotifyHandleInvalid   ErrorCode = 0x0714
	DeviceClientUnknown         ErrorCode = 0x0715
	DeviceNoMoreHandles         ErrorCode = 0x0716
	DeviceInvalidWatchsize      ErrorCode = 0x0717 // notification size too large
	DeviceNotInitialized        ErrorCode = 0x0718
	DeviceTimeOut               ErrorCode = 0x0719
	DeviceNoInterface           ErrorCode = 0x071A
	DeviceInvalidInterface      ErrorCode = 0x071B
	DeviceInvalidCLSID          ErrorCode = 0x071C
	DeviceInvalidObjectID       ErrorCode = 0x071D
	DeviceRequestIsPending      ErrorCode = 0x071E
	DeviceRequestIsAborted      ErrorCode = 0x071F
	DeviceSignalWarning         ErrorCode = 0x0720
	DeviceInvalidArrayIndex     ErrorCode = 0x0721
	DeviceSymbolNotActive       ErrorCode = 0x0722
	DeviceAccessDenied          ErrorCode = 0x0723

	// Client error codes (0x0740...): produced by the ADS client stack.
	ClientError             ErrorCode = 0x0740
	ClientInvalidParameter  ErrorCode = 0x0741
	ClientListEmpty         ErrorCode = 0x0742
	ClientVariableInUse     ErrorCode = 0x0743
	ClientDuplicateInvokeID ErrorCode = 0x0744
	ClientSyncTimeOut       ErrorCode = 0x0745
	ClientW32Error          ErrorCode = 0x0746
	ClientTimeoutInvalid    ErrorCode = 0x0747
	ClientPortNotOpen       ErrorCode = 0x0748
	ClientNoAmsAddr         ErrorCode = 0x0749
	// (0x074A...0x074F are unassigned.)
	ClientSyncInternal     ErrorCode = 0x0750
	ClientAddHash          ErrorCode = 0x0751
	ClientRemoveHash       ErrorCode = 0x0752
	ClientNoMoreSymbols    ErrorCode = 0x0753
	ClientSyncResInvalid   ErrorCode = 0x0754
	ClientSyncPortLocked   ErrorCode = 0x0755
	ClientRequestCancelled ErrorCode = 0x0756
)

// String returns the official constant name of the error code (the same name
// as the Beckhoff.TwinCAT.Ads AdsErrorCode enum member), or a hex fallback
// for codes this package does not name. It makes error logs self-describing:
// "server error 0x0710 (DeviceSymbolNotFound)".
func (c ErrorCode) String() string {
	switch c {
	// Global error codes.
	case NoError:
		return "NoError"
	case InternalError:
		return "InternalError"
	case NoRTime:
		return "NoRTime"
	case LockedMemoryError:
		return "LockedMemoryError"
	case MailBoxError:
		return "MailBoxError"
	case WrongHMsg:
		return "WrongHMsg"
	case TargetPortNotFound:
		return "TargetPortNotFound"
	case TargetMachineNotFound:
		return "TargetMachineNotFound"
	case UnknownCommandID:
		return "UnknownCommandID"
	case BadTaskID:
		return "BadTaskID"
	case NoIO:
		return "NoIO"
	case UnknownAmsCommand:
		return "UnknownAmsCommand"
	case Win32Error:
		return "Win32Error"
	case PortNotConnected:
		return "PortNotConnected"
	case InvalidAmsLength:
		return "InvalidAmsLength"
	case InvalidAmsNetID:
		return "InvalidAmsNetID"
	case LowInstallLevel:
		return "LowInstallLevel"
	case NoDebug:
		return "NoDebug"
	case PortDisabled:
		return "PortDisabled"
	case PortConnected:
		return "PortConnected"
	case AmsSyncWin32Error:
		return "AmsSyncWin32Error"
	case SyncTimeOut:
		return "SyncTimeOut"
	case AmsSyncAmsError:
		return "AmsSyncAmsError"
	case AmsSyncNoIndexMap:
		return "AmsSyncNoIndexMap"
	case InvalidAmsPort:
		return "InvalidAmsPort"
	case NoMemory:
		return "NoMemory"
	case TCPSendError:
		return "TCPSendError"
	case HostUnreachable:
		return "HostUnreachable"
	case AmsInvalidFragment:
		return "AmsInvalidFragment"
	case TlsSendError:
		return "TlsSendError"
	case AccessDenied:
		return "AccessDenied"

	// Router error codes.
	case NoLockedMemory:
		return "NoLockedMemory"
	case ResizeMemory:
		return "ResizeMemory"
	case MailboxFull:
		return "MailboxFull"
	case DebugBoxFull:
		return "DebugBoxFull"
	case UnknownPortType:
		return "UnknownPortType"
	case RouterNotInitialized:
		return "RouterNotInitialized"
	case PortAlreadyInUse:
		return "PortAlreadyInUse"
	case PortNotRegistered:
		return "PortNotRegistered"
	case NoMoreQueues:
		return "NoMoreQueues"
	case InvalidPort:
		return "InvalidPort"
	case RouterNotActive:
		return "RouterNotActive"
	case RouterFragmentBoxFull:
		return "RouterFragmentBoxFull"
	case RouterFragmentTimeout:
		return "RouterFragmentTimeout"
	case RouterPortToBeRemoved:
		return "RouterPortToBeRemoved"

	// Device error codes.
	case DeviceError:
		return "DeviceError"
	case DeviceServiceNotSupported:
		return "DeviceServiceNotSupported"
	case DeviceInvalidGroup:
		return "DeviceInvalidGroup"
	case DeviceInvalidOffset:
		return "DeviceInvalidOffset"
	case DeviceInvalidAccess:
		return "DeviceInvalidAccess"
	case DeviceInvalidSize:
		return "DeviceInvalidSize"
	case DeviceInvalidData:
		return "DeviceInvalidData"
	case DeviceNotReady:
		return "DeviceNotReady"
	case DeviceBusy:
		return "DeviceBusy"
	case DeviceInvalidContext:
		return "DeviceInvalidContext"
	case DeviceNoMemory:
		return "DeviceNoMemory"
	case DeviceInvalidParam:
		return "DeviceInvalidParam"
	case DeviceNotFound:
		return "DeviceNotFound"
	case DeviceSyntaxError:
		return "DeviceSyntaxError"
	case DeviceIncompatible:
		return "DeviceIncompatible"
	case DeviceExists:
		return "DeviceExists"
	case DeviceSymbolNotFound:
		return "DeviceSymbolNotFound"
	case DeviceSymbolVersionInvalid:
		return "DeviceSymbolVersionInvalid"
	case DeviceInvalidState:
		return "DeviceInvalidState"
	case DeviceTransModeNotSupported:
		return "DeviceTransModeNotSupported"
	case DeviceNotifyHandleInvalid:
		return "DeviceNotifyHandleInvalid"
	case DeviceClientUnknown:
		return "DeviceClientUnknown"
	case DeviceNoMoreHandles:
		return "DeviceNoMoreHandles"
	case DeviceInvalidWatchsize:
		return "DeviceInvalidWatchsize"
	case DeviceNotInitialized:
		return "DeviceNotInitialized"
	case DeviceTimeOut:
		return "DeviceTimeOut"
	case DeviceNoInterface:
		return "DeviceNoInterface"
	case DeviceInvalidInterface:
		return "DeviceInvalidInterface"
	case DeviceInvalidCLSID:
		return "DeviceInvalidCLSID"
	case DeviceInvalidObjectID:
		return "DeviceInvalidObjectID"
	case DeviceRequestIsPending:
		return "DeviceRequestIsPending"
	case DeviceRequestIsAborted:
		return "DeviceRequestIsAborted"
	case DeviceSignalWarning:
		return "DeviceSignalWarning"
	case DeviceInvalidArrayIndex:
		return "DeviceInvalidArrayIndex"
	case DeviceSymbolNotActive:
		return "DeviceSymbolNotActive"
	case DeviceAccessDenied:
		return "DeviceAccessDenied"

	// Client error codes.
	case ClientError:
		return "ClientError"
	case ClientInvalidParameter:
		return "ClientInvalidParameter"
	case ClientListEmpty:
		return "ClientListEmpty"
	case ClientVariableInUse:
		return "ClientVariableInUse"
	case ClientDuplicateInvokeID:
		return "ClientDuplicateInvokeID"
	case ClientSyncTimeOut:
		return "ClientSyncTimeOut"
	case ClientW32Error:
		return "ClientW32Error"
	case ClientTimeoutInvalid:
		return "ClientTimeoutInvalid"
	case ClientPortNotOpen:
		return "ClientPortNotOpen"
	case ClientNoAmsAddr:
		return "ClientNoAmsAddr"
	case ClientSyncInternal:
		return "ClientSyncInternal"
	case ClientAddHash:
		return "ClientAddHash"
	case ClientRemoveHash:
		return "ClientRemoveHash"
	case ClientNoMoreSymbols:
		return "ClientNoMoreSymbols"
	case ClientSyncResInvalid:
		return "ClientSyncResInvalid"
	case ClientSyncPortLocked:
		return "ClientSyncPortLocked"
	case ClientRequestCancelled:
		return "ClientRequestCancelled"
	}
	return fmt.Sprintf("ErrorCode(0x%04X)", uint32(c))
}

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
