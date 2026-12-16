// Command server runs the server half of the example stack: a symbolic ADS
// server with three symbols, one RPC method, and a background task that
// bumps a counter once a second and pushes on-change notifications. Start
// examples/router first, then this program.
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
	"github.com/PeterZerlauth/beckhoff/server"
)

// Demo layout, all in index group 1.
const (
	demoGroup   = 1
	offCounter  = 0 // UDINT
	offLevel    = 4 // REAL
	offGreeting = 8 // STRING(31), 32 bytes
	greetingLen = 32
)

func main() {
	srv := server.NewSymbolicServer(25000, "ExampleServer")

	// One byte slice backs all variables; the callbacks guard it with mu.
	var (
		mu   sync.Mutex
		data = make([]byte, offGreeting+greetingLen)
	)
	binary.LittleEndian.PutUint32(data[offCounter:], 42)
	binary.LittleEndian.PutUint32(data[offLevel:], math.Float32bits(3.5))
	copy(data[offGreeting:], "Hello from Go")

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
	// ReadWrite (0x09): the official write-then-read command — apply the
	// write, then answer with the new value in one request.
	srv.OnReadWrite = func(indexGroup, indexOffset uint32, readData, writeData []byte) ads.ErrorCode {
		if indexGroup != demoGroup ||
			uint64(indexOffset)+uint64(len(readData)) > uint64(len(data)) ||
			uint64(indexOffset)+uint64(len(writeData)) > uint64(len(data)) {
			return ads.DeviceSymbolNotFound
		}
		mu.Lock()
		defer mu.Unlock()
		copy(data[indexOffset:], writeData)
		copy(readData, data[indexOffset:indexOffset+uint32(len(readData))])
		return ads.NoError
	}

	srv.AddSymbol(server.Symbol{
		Name: "MAIN.nCounter", IndexGroup: demoGroup, IndexOffset: offCounter,
		Size: 4, DataType: ads.DtUInt32, Type: "UDINT",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.fLevel", IndexGroup: demoGroup, IndexOffset: offLevel,
		Size: 4, DataType: ads.DtReal32, Type: "REAL",
	})
	srv.AddSymbol(server.Symbol{
		Name: "MAIN.sGreeting", IndexGroup: demoGroup, IndexOffset: offGreeting,
		Size: greetingLen, DataType: ads.DtString, Type: "STRING(31)",
	})

	// RPC demo: FB_Math#M_Add takes two LREAL fields (16 raw bytes) and
	// returns their sum as an LREAL (8 bytes).
	srv.AddRpcMethod("FB_Math", "M_Add", func(readBuf, writeData []byte) ads.ErrorCode {
		if len(writeData) < 16 || len(readBuf) < 8 {
			return ads.DeviceInvalidSize
		}
		a := math.Float64frombits(binary.LittleEndian.Uint64(writeData[0:8]))
		b := math.Float64frombits(binary.LittleEndian.Uint64(writeData[8:16]))
		sum := a + b
		binary.LittleEndian.PutUint64(readBuf, math.Float64bits(sum))
		return ads.NoError
	})

	// Live data: bump nCounter once a second and push the change, so the
	// client example's notification subscription fires. Server-internal
	// changes must call NotifyChange themselves.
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
				mu.Unlock()
				srv.NotifyChange(demoGroup, offCounter)
			}
		}
	}()

	if err := srv.Start(); err != nil {
		log.Fatal(err)
	}
	defer srv.Stop()
	log.Println("ADS server registered via the router on port 25000")

	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
	close(done)
}
