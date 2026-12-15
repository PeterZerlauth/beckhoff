package client

// AccessCapabilities is a bitmask of the access paths a client may use,
// mirroring the official TwinCAT AccessCapabilities enum. The sum-command
// gates change client behavior: SumRead/SumReadMap use the batch command
// only with AccessSumCommandRead, SumWrite/SumWriteMap only with
// AccessSumCommandWrite — without them the client falls back to individual
// accesses, exactly as it does when a server rejects the sum command. The
// remaining flags are informational, matching the official stack.
type AccessCapabilities uint8

const (
	// AccessDataTypeSupport reports data-type support (informational).
	AccessDataTypeSupport AccessCapabilities = 1
	// AccessSymbolBrowsing reports symbol-browsing support (informational).
	AccessSymbolBrowsing AccessCapabilities = 2
	// AccessValueRead reports value-read support (informational).
	AccessValueRead AccessCapabilities = 4
	// AccessValueWrite reports value-write support (informational).
	AccessValueWrite AccessCapabilities = 8
	// AccessValueNotifications reports value-change notification support
	// (informational).
	AccessValueNotifications AccessCapabilities = 0x10
	// AccessSumCommandRead gates the sum-command read path.
	AccessSumCommandRead AccessCapabilities = 0x20
	// AccessSumCommandWrite gates the sum-command write path.
	AccessSumCommandWrite AccessCapabilities = 0x40
	// AccessNone disables every access path.
	AccessNone AccessCapabilities = 0
	// AccessMaskSumCommands covers both sum-command gates.
	AccessMaskSumCommands AccessCapabilities = 0x60
	// AccessDefault is the official default: every access path active.
	AccessDefault AccessCapabilities = 0x7F
)

// Capabilities reports the client's access capabilities.
func (c *Client) Capabilities() AccessCapabilities {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accessCaps
}

// SetAccessCapabilities sets the client's access capabilities; the default
// is AccessDefault. The sum-command gates decide whether the Sum* batch
// commands are used or the client falls back to individual accesses.
func (c *Client) SetAccessCapabilities(caps AccessCapabilities) {
	c.mu.Lock()
	c.accessCaps = caps
	c.mu.Unlock()
}
