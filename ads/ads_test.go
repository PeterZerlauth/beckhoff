package ads

import (
	"strings"
	"testing"
)

// TestErrorCodeString verifies the name mapping in every error range plus
// the hex fallback for unnamed codes.
func TestErrorCodeString(t *testing.T) {
	tests := []struct {
		code ErrorCode
		want string
	}{
		// Global range.
		{NoError, "NoError"},
		{TargetPortNotFound, "TargetPortNotFound"},
		{AccessDenied, "AccessDenied"},
		// Router range.
		{MailboxFull, "MailboxFull"},
		{RouterPortToBeRemoved, "RouterPortToBeRemoved"},
		// Device range.
		{DeviceError, "DeviceError"},
		{DeviceServiceNotSupported, "DeviceServiceNotSupported"},
		{DeviceSymbolNotFound, "DeviceSymbolNotFound"},
		{DeviceSymbolVersionInvalid, "DeviceSymbolVersionInvalid"},
		{DeviceAccessDenied, "DeviceAccessDenied"},
		// Client range.
		{ClientError, "ClientError"},
		{ClientRequestCancelled, "ClientRequestCancelled"},
		// Unnamed codes fall back to hex, never empty.
		{ErrorCode(0x074A), "ErrorCode(0x074A)"},
		{ErrorCode(0xDEAD), "ErrorCode(0xDEAD)"},
	}
	for _, tc := range tests {
		if got := tc.code.String(); got != tc.want {
			t.Errorf("ErrorCode(%#x).String() = %q, want %q", uint32(tc.code), got, tc.want)
		}
	}
}

// TestErrorCodeStringUnique checks that no two named constants collide on
// the same name — the switch in String mirrors the constant block, and a
// copy-paste slip would surface here as a duplicated string.
func TestErrorCodeStringUnique(t *testing.T) {
	seen := make(map[string]ErrorCode)
	codes := []ErrorCode{
		NoError, InternalError, NoRTime, LockedMemoryError, MailBoxError,
		WrongHMsg, TargetPortNotFound, TargetMachineNotFound, UnknownCommandID,
		BadTaskID, NoIO, UnknownAmsCommand, Win32Error, PortNotConnected,
		InvalidAmsLength, InvalidAmsNetID, LowInstallLevel, NoDebug,
		PortDisabled, PortConnected, AmsSyncWin32Error, SyncTimeOut,
		AmsSyncAmsError, AmsSyncNoIndexMap, InvalidAmsPort, NoMemory,
		TCPSendError, HostUnreachable, AmsInvalidFragment, TlsSendError,
		AccessDenied,
		NoLockedMemory, ResizeMemory, MailboxFull, DebugBoxFull,
		UnknownPortType, RouterNotInitialized, PortAlreadyInUse,
		PortNotRegistered, NoMoreQueues, InvalidPort, RouterNotActive,
		RouterFragmentBoxFull, RouterFragmentTimeout, RouterPortToBeRemoved,
		DeviceError, DeviceServiceNotSupported, DeviceInvalidGroup,
		DeviceInvalidOffset, DeviceInvalidAccess, DeviceInvalidSize,
		DeviceInvalidData, DeviceNotReady, DeviceBusy, DeviceInvalidContext,
		DeviceNoMemory, DeviceInvalidParam, DeviceNotFound, DeviceSyntaxError,
		DeviceIncompatible, DeviceExists, DeviceSymbolNotFound,
		DeviceSymbolVersionInvalid, DeviceInvalidState,
		DeviceTransModeNotSupported, DeviceNotifyHandleInvalid,
		DeviceClientUnknown, DeviceNoMoreHandles, DeviceInvalidWatchsize,
		DeviceNotInitialized, DeviceTimeOut, DeviceNoInterface,
		DeviceInvalidInterface, DeviceInvalidCLSID, DeviceInvalidObjectID,
		DeviceRequestIsPending, DeviceRequestIsAborted, DeviceSignalWarning,
		DeviceInvalidArrayIndex, DeviceSymbolNotActive, DeviceAccessDenied,
		ClientError, ClientInvalidParameter, ClientListEmpty,
		ClientVariableInUse, ClientDuplicateInvokeID, ClientSyncTimeOut,
		ClientW32Error, ClientTimeoutInvalid, ClientPortNotOpen,
		ClientNoAmsAddr, ClientSyncInternal, ClientAddHash, ClientRemoveHash,
		ClientNoMoreSymbols, ClientSyncResInvalid, ClientSyncPortLocked,
		ClientRequestCancelled,
	}
	for _, c := range codes {
		name := c.String()
		if name == "" || strings.HasPrefix(name, "ErrorCode(") {
			t.Errorf("ErrorCode(%#x) has no name (got %q)", uint32(c), name)
			continue
		}
		if prev, ok := seen[name]; ok && prev != c {
			t.Errorf("duplicate name %q for codes %#x and %#x", name, uint32(prev), uint32(c))
		}
		seen[name] = c
	}
	if len(seen) != len(codes) {
		t.Errorf("named codes: %d unique names for %d codes", len(seen), len(codes))
	}
}
