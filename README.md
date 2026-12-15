# Beckhoff ADS Server for Go

An experimental, lightweight implementation of a **Beckhoff ADS server** written in Go.

The server provides an in-memory ADS endpoint for development, testing, and simulation. It lets you exercise ADS communication without connecting to a physical PLC.

> **Experimental:** This project is still under development and does not aim to provide complete TwinCAT ADS compatibility. The current implementation communicates through an AMS Router; a standalone Linux router is still an open development item.

## Features

- ADS TCP communication through an AMS Router.
- Support for the following ADS commands:
  - Read
  - Write
  - ReadWrite
  - Read Device Info
  - Read State
- Custom read and write handling through server callbacks.
- Structured logging to the terminal and a file.
- In-memory operation for test and simulation scenarios.

## Current limitations and planned work

The implementation is experimental. Current areas for improvement include:

- ADS symbol support.
- A standalone AMS Router for Linux.
- An ADS client for integration testing and development.
- ADS notifications and broader protocol coverage.

See [Roadmap.md](Roadmap.md) for the project's tracked improvements and fixes.

## Installation

Add the module to your Go project:

```sh
go get github.com/PeterZerlauth/beckhoff
```

For a new application, create a module first:

```sh
mkdir ads-simulator
cd ads-simulator
go mod init example.com/ads-simulator
go get github.com/PeterZerlauth/beckhoff
```

## Quick start

The following example starts an ADS server using port `25000` and keeps the process running:

```go
package main

import (
	"log"

	"github.com/PeterZerlauth/beckhoff/server"
)

func main() {
	adsServer := server.NewServer(25000, "My ADS Server")

	if err := adsServer.Start(); err != nil {
		log.Fatalf("start ADS server: %v", err)
	}

	select {}
}
```

This is a minimal example. Add application-specific lifecycle handling when integrating the server into a larger process.

## Handling ADS requests

The server exposes callbacks for handling ADS requests. Register them after creating the server. The snippets below assume `adsServer` has been created as shown in [Quick start](#quick-start). Add these imports where needed:

```go
import (
	"encoding/binary"

	"github.com/PeterZerlauth/beckhoff/ads"
)
```

The `OnWrite` example follows the naming and payload pattern implied by the other callbacks; verify its exact signature against the current implementation before copying it into an application.

### Read

A read callback receives the index group, index offset, and a buffer to populate with the response data.

```go
adsServer.OnRead = func(indexGroup, indexOffset uint32, readData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 1 && len(readData) >= 2 {
		binary.LittleEndian.PutUint16(readData, 42)
	}

	return ads.NoError
}
```

This example exposes the value `42` as a 16-bit little-endian value at index group `1000`, index offset `1`. For a simulator that models real device behavior, return the appropriate ADS error code for unsupported addresses or invalid buffer lengths instead of reporting success for every request.

### Write

A write callback receives the index group, index offset, and incoming data. For example, a 16-bit value can be decoded with `binary.LittleEndian.Uint16`:

```go
adsServer.OnWrite = func(indexGroup, indexOffset uint32, writeData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 1 && len(writeData) >= 2 {
		value := binary.LittleEndian.Uint16(writeData)
		adsServer.Log().Info("ADS write", "indexGroup", indexGroup, "indexOffset", indexOffset, "value", value)
	}

	return ads.NoError
}
```

As with the read example, handle unsupported addresses and malformed payloads with the appropriate ADS error code for your application.

### ReadWrite

A ReadWrite callback receives both the incoming write data and the buffer to populate with the read response. This example doubles a 16-bit input value:

```go
adsServer.OnReadWrite = func(indexGroup, indexOffset uint32, readData, writeData []byte) ads.ErrorCode {
	if indexGroup == 1000 && indexOffset == 3 && len(writeData) >= 2 && len(readData) >= 2 {
		input := binary.LittleEndian.Uint16(writeData)
		result := input * 2
		binary.LittleEndian.PutUint16(readData, result)
	}

	return ads.NoError
}
```

The example uses little-endian encoding and checks both buffer lengths before reading or writing a 16-bit value.

## Logging

The server exposes its logger through `adsServer.Log()`. The examples use structured key-value fields:

```go
adsServer.Log().Info("ADS request", "indexGroup", indexGroup, "indexOffset", indexOffset)
```

The project supports logging to the terminal and to a file. Keep request logging selective in high-throughput scenarios to avoid unnecessary I/O and logging overhead.

## Contributing

Contributions are welcome. Useful areas include:

- Improving protocol compatibility with TwinCAT ADS.
- Implementing ADS symbol support and notifications.
- Developing a standalone AMS Router for Linux.
- Building an ADS client for testing and development.
- Improving packet parsing, validation, and error handling.
- Adding unit tests, integration tests, and benchmarks.
- Improving logging and diagnostics.

For substantial changes, open an issue or discuss the proposed approach before starting implementation. Keep changes focused and include tests for new behavior.

