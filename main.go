package main

import (
	"encoding/binary"
	"log"
	"math"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// Demo data layout, all in index group 1:
//
//	(1, 0)  MAIN.nCounter  UDINT      4 bytes
//	(1, 4)  MAIN.fLevel    REAL       4 bytes
//	(1, 8)  MAIN.bToggle   BOOL       1 byte
//	(1, 16) MAIN.sGreeting STRING     32 bytes
//	(1, 64) MAIN.sWide     WSTRING    42 bytes (WSTRING(20))
const (
	demoGroup   = 1
	offCounter  = 0
	offLevel    = 4
	offToggle   = 8
	offGreeting = 16
	greetingLen = 32
	offWide     = 64
	wideLen     = 42 // WSTRING(20): 20 UTF-16 code units + NUL
)

func main() {

	// The router reads its configuration from settings.json in the working
	// directory.
	rt := router.NewRouter()
	if err := rt.Start(); err != nil {
		log.Fatal(err)
	}
	defer rt.Stop()

	srv := server.NewSymbolicServer(25000, "My ADS Server")

	// The demo process image: one byte slice backing all variables, served
	// through OnRead/OnWrite. The mutex guards it against the notification
	// reader and the change ticker below; callbacks run under the server
	// lock, the ticker must never hold mu across a NotifyChange call.
	var (
		mu   sync.Mutex
		data = make([]byte, offWide+wideLen)
	)
	binary.LittleEndian.PutUint32(data[offCounter:], 42)
	binary.LittleEndian.PutUint32(data[offLevel:], math.Float32bits(3.5))
	copy(data[offGreeting:], "Hello from Go")
	wideInit, err := symbol.EncodeWString("Grüße aus Go", wideLen)
	if err != nil {
		log.Fatal(err) // unreachable: the buffer comfortably fits the string
	}
	copy(data[offWide:], wideInit)

	srv.OnRead = func(indexGroup, indexOffset uint32, buf []byte) ads.ErrorCode {
		if indexGroup != demoGroup || uint64(indexOffset)+uint64(len(buf)) > uint64(len(data)) {
			return ads.DeviceSymbolNotFound
		}
		mu.Lock()
		defer mu.Unlock()
		copy(buf, data[int(indexOffset):int(indexOffset)+len(buf)])
		return ads.NoError
	}

	srv.OnWrite = func(indexGroup, indexOffset uint32, writeData []byte) ads.ErrorCode {
		if indexGroup != demoGroup || uint64(indexOffset)+uint64(len(writeData)) > uint64(len(data)) {
			return ads.DeviceSymbolNotFound
		}
		mu.Lock()
		defer mu.Unlock()
		copy(data[indexOffset:], writeData)
		return ads.NoError
	}

	// Map names onto the buffer addresses.
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: demoGroup, IndexOffset: offCounter,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.fLevel", IndexGroup: demoGroup, IndexOffset: offLevel,
		Size: 4, DataType: ads.DtReal32, Type: "REAL",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.bToggle", IndexGroup: demoGroup, IndexOffset: offToggle,
		Size: 1, DataType: ads.DtBit, Type: "BOOL",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.sGreeting", IndexGroup: demoGroup, IndexOffset: offGreeting,
		Size: greetingLen, DataType: ads.DtString, Type: "STRING(31)",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.sWide", IndexGroup: demoGroup, IndexOffset: offWide,
		Size: wideLen, DataType: ads.DtWString, Type: "WSTRING(20)",
	})

	// RPC method demo — an FB_Math shape (TcRpcEnable): M_ADD takes a struct
	// input (two LREAL fields, marshalled as 16 raw bytes) and returns their
	// sum as LREAL; the read-only property LastResult exposes the most
	// recent result through the official __get convention (the access path
	// is "FB_Math#LastResult" — the prefix is stripped). Clients call these
	// with client.InvokeRpcMethod; the parameter layout is
	// application-defined (this module has no type system).
	var lastResult float64
	srv.AddRpcMethod("FB_Math", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) < 16 || len(readBuf) < 8 {
			return ads.DeviceInvalidSize
		}
		a := math.Float64frombits(binary.LittleEndian.Uint64(writeData[0:8]))
		b := math.Float64frombits(binary.LittleEndian.Uint64(writeData[8:16]))
		// The handlers run under the server lock; lastResult has no other
		// accessor, so no extra mutex is needed.
		lastResult = a + b
		binary.LittleEndian.PutUint64(readBuf, math.Float64bits(lastResult))
		return ads.NoError
	})
	srv.AddRpcMethod("FB_Math", "__getLastResult", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) > 0 {
			return ads.DeviceInvalidAccess // read-only property: a set is rejected
		}
		if len(readBuf) < 8 {
			return ads.DeviceInvalidSize
		}
		binary.LittleEndian.PutUint64(readBuf, math.Float64bits(lastResult))
		return ads.NoError
	})

	// Simulate live process data: bump nCounter and toggle bToggle once a
	// second, then push both through NotifyChange so on-change subscribers
	// see a real change stream. Writes from clients notify automatically;
	// this is what server-internal changes need.
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				mu.Lock()
				binary.LittleEndian.PutUint32(
					data[offCounter:],
					binary.LittleEndian.Uint32(data[offCounter:])+1,
				)
				data[offToggle] ^= 1
				mu.Unlock()

				srv.NotifyChange(demoGroup, offCounter)
				srv.NotifyChange(demoGroup, offToggle)
			}
		}
	}()

	// Start server
	if err := srv.Start(); err != nil {
		log.Fatalf("Failed to start: %v", err)
	}
	defer srv.Stop()

	// Wait for CTRL+C
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
	close(done)
}
