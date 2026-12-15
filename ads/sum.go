package ads

// Sum command index groups (ADSIGRP_SUMUP_*): reserved index groups a batch
// of sub-operations is sent to as a single Read/Write request. indexOffset
// carries the entry count and the write data the marshalled entry list (see
// the sum package for the wire format). The official runtime implements
// these groups; a server that answers DeviceServiceNotSupported makes
// official clients fall back to discrete sub-commands.
const (
	// IgrpSumRead bundles reads of memory blocks (ADSIGRP_SUMUP_READ).
	IgrpSumRead uint32 = 0xF080
	// IgrpSumWrite bundles writes of memory blocks (ADSIGRP_SUMUP_WRITE).
	IgrpSumWrite uint32 = 0xF081
	// IgrpSumReadWrite bundles read/write operations (ADSIGRP_SUMUP_READWRITE).
	IgrpSumReadWrite uint32 = 0xF082

	// The remaining sum groups: extended read batches (the official
	// SumReadEx/SumReadEx2) and notification batches. The Go stack does not
	// implement them; servers answering DeviceServiceNotSupported make
	// official clients fall back to discrete sub-commands.
	IgrpSumReadEx          uint32 = 0xF083
	IgrpSumReadEx2         uint32 = 0xF084
	IgrpSumAddNotification uint32 = 0xF085
	IgrpSumDelNotification uint32 = 0xF086
)
