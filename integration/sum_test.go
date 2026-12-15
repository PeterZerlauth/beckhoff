package integration

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
)

// TestSumCommandsEndToEnd verifies sum commands over the full stack: batch
// writes and batch reads of the symbolic server's symbols in single requests,
// consistent with individual name-based access.
func TestSumCommandsEndToEnd(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)

	symValue, err := c.NewSymbol("MAIN.nValue")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.nValue): %v", err)
	}
	symCounter, err := c.NewSymbol("MAIN.nCounter")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.nCounter): %v", err)
	}
	symGreeting, err := c.NewSymbol("MAIN.sGreeting")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.sGreeting): %v", err)
	}
	symTrigger, err := c.NewSymbol("MAIN.nTrigger")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.nTrigger): %v", err)
	}

	t.Run("SumWrite", func(t *testing.T) {
		res, err := c.SumWrite(
			[]*client.Symbol{symCounter, symGreeting, symTrigger},
			[][]byte{
				binary.LittleEndian.AppendUint32(nil, 0xDEADBEEF),
				[]byte("HELLO SUM"),
				{7, 0},
			})
		if err != nil {
			t.Fatalf("SumWrite: %v", err)
		}
		if res.Result != ads.NoError {
			t.Fatalf("SumWrite result = 0x%04X, want NoError (errors: %v)", res.Result, res.Errors)
		}
	})

	t.Run("SumRead", func(t *testing.T) {
		res, err := c.SumRead(symValue, symCounter, symGreeting, symTrigger)
		if err != nil {
			t.Fatalf("SumRead: %v", err)
		}
		if res.Result != ads.NoError {
			t.Fatalf("SumRead result = 0x%04X, want NoError (errors: %v)", res.Result, res.Errors)
		}
		if len(res.Data) != 4 {
			t.Fatalf("SumRead returned %d data blocks, want 4", len(res.Data))
		}
		if got := binary.LittleEndian.Uint16(res.Data[0]); got != 42 {
			t.Errorf("MAIN.nValue = %d, want 42", got)
		}
		if got := binary.LittleEndian.Uint32(res.Data[1]); got != 0xDEADBEEF {
			t.Errorf("MAIN.nCounter = 0x%08X, want 0xDEADBEEF", got)
		}
		if got := strings.TrimRight(string(res.Data[2]), "\x00"); got != "HELLO SUM" {
			t.Errorf("MAIN.sGreeting = %q, want %q", got, "HELLO SUM")
		}
		if got := binary.LittleEndian.Uint16(res.Data[3]); got != 7 {
			t.Errorf("MAIN.nTrigger = %d, want 7", got)
		}
	})

	t.Run("ConsistentWithSingleAccess", func(t *testing.T) {
		buf, err := c.ReadByNameAny("MAIN.nCounter", 4)
		if err != nil {
			t.Fatalf("ReadByNameAny: %v", err)
		}
		res, err := c.SumRead(symCounter)
		if err != nil {
			t.Fatalf("SumRead: %v", err)
		}
		if string(buf) != string(res.Data[0]) {
			t.Errorf("single read = % X, batch read = % X", buf, res.Data[0])
		}
	})
}

// TestSumCapabilityGateEndToEnd verifies the sum-command capability gate
// over the full stack: with both gates off, SumWrite/SumRead fall back to
// individual accesses and still produce correct results.
func TestSumCapabilityGateEndToEnd(t *testing.T) {
	startRouter(t)
	startSymbolicServer(t, serverPort1, "PLC-1", 42)

	c := connectClient(t, serverPort1)
	c.SetAccessCapabilities(client.AccessNone) // no sum paths at all

	symValue, err := c.NewSymbol("MAIN.nValue")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.nValue): %v", err)
	}
	symCounter, err := c.NewSymbol("MAIN.nCounter")
	if err != nil {
		t.Fatalf("NewSymbol(MAIN.nCounter): %v", err)
	}

	// The write goes through as individual writes.
	res, err := c.SumWrite([]*client.Symbol{symCounter},
		[][]byte{binary.LittleEndian.AppendUint32(nil, 0x12345678)})
	if err != nil {
		t.Fatalf("SumWrite: %v", err)
	}
	if res.Result != ads.NoError {
		t.Fatalf("SumWrite result = 0x%04X, want NoError (errors: %v)", res.Result, res.Errors)
	}

	// The read goes through as individual reads.
	res, err = c.SumRead(symValue, symCounter)
	if err != nil {
		t.Fatalf("SumRead: %v", err)
	}
	if res.Result != ads.NoError {
		t.Fatalf("SumRead result = 0x%04X, want NoError (errors: %v)", res.Result, res.Errors)
	}
	if got := binary.LittleEndian.Uint16(res.Data[0]); got != 42 {
		t.Errorf("MAIN.nValue = %d, want 42", got)
	}
	if got := binary.LittleEndian.Uint32(res.Data[1]); got != 0x12345678 {
		t.Errorf("MAIN.nCounter = 0x%08X, want 0x12345678", got)
	}
}
