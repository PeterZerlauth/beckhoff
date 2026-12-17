package client

import (
	"errors"
	"fmt"
	"sort"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/sum"
)

// sumChunkLimit bounds one sum batch request; a variable (not a constant) so
// tests can exercise the chunked path. Batches larger than the limit travel
// as several sum requests.
var sumChunkLimit = uint64(ams.MaxPacketSize)

// SumResult is the outcome of a sum batch request: one result per entry.
type SumResult struct {
	// Result is the overall batch result: NoError when every entry
	// succeeded, otherwise the first entry error.
	Result ads.ErrorCode
	// Errors holds the per-entry result codes, one per requested symbol.
	Errors []ads.ErrorCode
	// Data holds the per-entry read data; a failed entry's slot is nil.
	Data [][]byte
}

// SumRead reads the values of the given symbols in a single batch request
// (ADSIGRP_SUMUP_READ), falling back to individual reads when the server
// rejects the sum command. The batch is attempted only while the client's
// AccessSumCommandRead capability is set (see SetAccessCapabilities);
// otherwise the entries are read individually. values[i] corresponds to
// symbols[i]; a returned error means the batch never completed (a transport
// failure or a server error that is not a sum-command rejection) —
// per-entry failures are reported in the result instead.
//
// Symbol handles are resolved through the symbols' cached handles (see
// Symbol.Read); a symbol table that changes mid-batch leaves the affected
// entries with a stale-handle error — re-resolve them with NewSymbol.
func (c *Client) SumRead(symbols ...*Symbol) (*SumResult, error) {
	if len(symbols) == 0 {
		return &SumResult{Result: ads.NoError}, nil
	}

	handles, err := c.sumHandles(symbols)
	if err != nil {
		return nil, err
	}
	sizes := make([]int, len(symbols))
	for i, s := range symbols {
		sizes[i] = sumSymbolSize(s.info.Size)
	}

	result := &SumResult{
		Errors: make([]ads.ErrorCode, len(symbols)),
		Data:   make([][]byte, len(symbols)),
	}
	for start := 0; start < len(symbols); {
		// Grow the batch while the request headers and the response fit
		// the packet limit.
		end := start + 1
		for end < len(symbols) {
			n := end - start + 1
			req := uint64(sum.HeaderSize) * uint64(n)
			resp := 4*uint64(n) + sumSizes(sizes, start, end+1)
			if req > sumChunkLimit || resp > sumChunkLimit {
				break
			}
			end++
		}
		if err := c.sumReadChunk(handles[start:end], sizes[start:end], result, start); err != nil {
			return nil, err
		}
		start = end
	}
	return finishSum(result), nil
}

// SumWrite writes values[i] to symbols[i] in a single batch request
// (ADSIGRP_SUMUP_WRITE), falling back to individual writes when the server
// rejects the sum command. The batch is attempted only while the client's
// AccessSumCommandWrite capability is set (see SetAccessCapabilities);
// otherwise the entries are written individually. A returned error means the
// batch never completed; per-entry failures are reported in the result
// instead.
func (c *Client) SumWrite(symbols []*Symbol, values [][]byte) (*SumResult, error) {
	if len(symbols) != len(values) {
		return nil, errors.New("ads client: SumWrite: symbol and value count mismatch")
	}
	if len(symbols) == 0 {
		return &SumResult{Result: ads.NoError}, nil
	}

	handles, err := c.sumHandles(symbols)
	if err != nil {
		return nil, err
	}

	result := &SumResult{Errors: make([]ads.ErrorCode, len(symbols))}
	for start := 0; start < len(symbols); {
		// Grow the batch while the request (headers + data) fits the
		// packet limit.
		end := start + 1
		for end < len(symbols) {
			req := uint64(sum.HeaderSize)*uint64(end-start+1) + sumDataSizes(values, start, end+1)
			if req > sumChunkLimit {
				break
			}
			end++
		}
		if err := c.sumWriteChunk(handles[start:end], values[start:end], result, start); err != nil {
			return nil, err
		}
		start = end
	}
	return finishSum(result), nil
}

// SumEntryResult is the outcome of one batch entry: its result code and,
// for reads, its data (nil on failure).
type SumEntryResult struct {
	// Err is the entry's result code (NoError on success).
	Err ads.ErrorCode
	// Data is the entry's read data; nil on failure or for writes.
	Data []byte
}

// SumReadMap is the map form of SumRead: it reads the values of every symbol
// in a single batch request and returns the per-symbol results keyed by the
// map keys (which may be any labels, not necessarily symbol names). The
// batch order follows the sorted keys, so the request layout is stable.
func (c *Client) SumReadMap(symbols map[string]*Symbol) (map[string]SumEntryResult, error) {
	if len(symbols) == 0 {
		return map[string]SumEntryResult{}, nil
	}
	keys, symbolList, err := sumMapPlan(symbols)
	if err != nil {
		return nil, err
	}

	res, err := c.SumRead(symbolList...)
	if err != nil {
		return nil, err
	}

	out := make(map[string]SumEntryResult, len(keys))
	for i, k := range keys {
		out[k] = SumEntryResult{Err: res.Errors[i], Data: res.Data[i]}
	}
	return out, nil
}

// SumWriteMap is the map form of SumWrite: it writes values[k] to symbols[k] in
// a single batch request and returns the per-symbol results keyed by the map
// keys (their Data is always nil). Every symbol needs a value; the batch
// order follows the sorted keys.
func (c *Client) SumWriteMap(symbols map[string]*Symbol, values map[string][]byte) (map[string]SumEntryResult, error) {
	if len(symbols) == 0 {
		return map[string]SumEntryResult{}, nil
	}
	keys, symbolList, err := sumMapPlan(symbols)
	if err != nil {
		return nil, err
	}
	valList := make([][]byte, len(keys))
	for i, k := range keys {
		v, ok := values[k]
		if !ok {
			return nil, fmt.Errorf("ads client: SumWriteMap: no value for symbol %q", k)
		}
		valList[i] = v
	}

	res, err := c.SumWrite(symbolList, valList)
	if err != nil {
		return nil, err
	}

	out := make(map[string]SumEntryResult, len(keys))
	for i, k := range keys {
		out[k] = SumEntryResult{Err: res.Errors[i]}
	}
	return out, nil
}

// sumMapPlan extracts the sorted keys and the matching symbol list from a
// map-form batch; nil symbols are rejected.
func sumMapPlan(symbols map[string]*Symbol) (keys []string, symbolList []*Symbol, err error) {
	keys = make([]string, 0, len(symbols))
	for k := range symbols {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	symbolList = make([]*Symbol, len(keys))
	for i, k := range keys {
		s := symbols[k]
		if s == nil {
			return nil, nil, fmt.Errorf("ads client: sum batch: nil symbol for key %q", k)
		}
		symbolList[i] = s
	}
	return keys, symbolList, nil
}

// sumHandles resolves the batch's symbol handles through the symbols'
// cached handles.
func (c *Client) sumHandles(symbols []*Symbol) ([]uint32, error) {
	handles := make([]uint32, len(symbols))
	for i, s := range symbols {
		h, err := s.cachedHandle()
		if err != nil {
			return nil, fmt.Errorf("ads sum: %w", err)
		}
		handles[i] = h
	}
	return handles, nil
}

// sumReadChunk reads one chunk of the batch and folds the per-entry results
// into result at offset start.
func (c *Client) sumReadChunk(handles []uint32, sizes []int, result *SumResult, start int) error {
	// The sum-command capability gate: without AccessSumCommandRead the
	// batch is never attempted and the entries are read individually.
	if c.Capabilities()&AccessSumCommandRead != 0 {
		entries := make([]sum.ReadEntry, len(handles))
		for i, h := range handles {
			entries[i] = sum.ReadEntry{
				IndexGroup:  uint32(ads.IndexGroupSymbolValueByHandle),
				IndexOffset: h,
				Length:      sizes[i],
			}
		}
		readLen := 4*len(handles) + int(sumSizes(sizes, 0, len(sizes)))
		readBuf := make([]byte, readLen)

		err := c.ReadWrite(ads.IgrpSumRead, uint32(len(handles)), readBuf, sum.MarshalReadHeaders(entries))
		if err == nil {
			codes, data, perr := sum.ParseReadResponse(readBuf, len(handles), sizes)
			if perr != nil {
				return fmt.Errorf("ads sumread: %w", perr)
			}
			copy(result.Errors[start:], codes)
			for i, d := range data {
				if codes[i] == ads.NoError {
					result.Data[start+i] = d
				}
			}
			return nil
		}
		if !sumRejected(err) {
			return err
		}
		// The server rejected the sum command: read the entries
		// individually.
	}

	for i, h := range handles {
		buf := make([]byte, sizes[i])
		if rerr := c.ReadByHandle(h, buf); rerr != nil {
			var se *StatusError
			if !errors.As(rerr, &se) {
				return rerr
			}
			result.Errors[start+i] = se.Code
		} else {
			result.Data[start+i] = buf
		}
	}
	return nil
}

// sumWriteChunk writes one chunk of the batch and folds the per-entry
// results into result at offset start.
func (c *Client) sumWriteChunk(handles []uint32, values [][]byte, result *SumResult, start int) error {
	// The sum-command capability gate: without AccessSumCommandWrite the
	// batch is never attempted and the entries are written individually.
	if c.Capabilities()&AccessSumCommandWrite != 0 {
		entries := make([]sum.WriteEntry, len(handles))
		for i, h := range handles {
			entries[i] = sum.WriteEntry{
				IndexGroup:  uint32(ads.IndexGroupSymbolValueByHandle),
				IndexOffset: h,
				Data:        values[i],
			}
		}

		// The sum-write response carries one result code per entry.
		readBuf := make([]byte, 4*len(handles))

		err := c.ReadWrite(ads.IgrpSumWrite, uint32(len(handles)), readBuf, sum.BuildWritePayload(entries))
		if err == nil {
			codes, perr := sum.ParseWriteResults(readBuf, len(handles))
			if perr != nil {
				return fmt.Errorf("ads sumwrite: %w", perr)
			}
			copy(result.Errors[start:], codes)
			return nil
		}
		if !sumRejected(err) {
			return err
		}
		// The server rejected the sum command: write the entries
		// individually.
	}

	for i, h := range handles {
		if werr := c.WriteByHandle(h, values[i]); werr != nil {
			var se *StatusError
			if !errors.As(werr, &se) {
				return werr
			}
			result.Errors[start+i] = se.Code
		}
	}
	return nil
}

// finishSum sets the overall result: the first entry error, or NoError.
func finishSum(result *SumResult) *SumResult {
	for _, code := range result.Errors {
		if code != ads.NoError {
			result.Result = code
			return result
		}
	}
	result.Result = ads.NoError
	return result
}

// sumSymbolSize is the byte size of a symbol in a batch: bit symbols report
// a size of 0 and travel as one byte (the same convention as Symbol.Value).
func sumSymbolSize(size uint32) int {
	if size == 0 {
		return 1
	}
	return int(size)
}

// sumSizes sums sizes[start:end].
func sumSizes(sizes []int, start, end int) uint64 {
	var total uint64
	for _, n := range sizes[start:end] {
		total += uint64(n)
	}
	return total
}

// sumDataSizes sums the data lengths of values[start:end].
func sumDataSizes(values [][]byte, start, end int) uint64 {
	var total uint64
	for _, v := range values[start:end] {
		total += uint64(len(v))
	}
	return total
}

// sumRejected reports whether err is the server rejecting the sum command
// itself, which triggers the fallback to discrete sub-commands — the same
// codes the official client falls back on.
func sumRejected(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case ads.UnknownAmsCommand, ads.DeviceServiceNotSupported, ads.DeviceInvalidGroup:
		return true
	}
	return false
}
