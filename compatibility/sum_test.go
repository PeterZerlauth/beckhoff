package compatibility

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

// sumGoSrvPort is the AMS port of the Go server in the sum-command scenario.
const sumGoSrvPort = 25099

// TestSumCommandInterop verifies the sum commands against the official C#
// client: the host resolves two symbol handles and reads/writes them in
// single batch requests (ADSIGRP_SUMUP_READ / ADSIGRP_SUMUP_WRITE) against
// the Go server, asserting the official client executes them as sum commands
// and reads the written values back.
func TestSumCommandInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	dll := buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "SumClient"), "SumClient.csproj", "SumClient.dll")

	// The router reads settings.json from the working directory.
	work := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "SumInteropRouter",
    "NetId": %q,
    "TcpPort": %d,
    "RemoteConnections": []
  }
}`, testNetId, routerPort)
	if err := os.WriteFile(filepath.Join(work, "settings.json"), []byte(cfg), 0o666); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	logger.GetLogger(t.TempDir(), 7)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("router start: %v", err)
	}
	t.Cleanup(r.Stop)

	// Go server fixture: MAIN.nValue (uint16, init 77) and MAIN.nCounter
	// (uint32, init 0), both readable and writable.
	goSrv := server.NewSymbolicServer(sumGoSrvPort, "SumInteropServer")
	var value uint16 = 77 // only touched from callbacks, which the server serialises
	var written uint32    // "
	goSrv.Server.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		switch {
		case g == 1 && o == 1 && len(buf) >= 2:
			binary.LittleEndian.PutUint16(buf, value)
			return ads.NoError
		case g == 1 && o == 5 && len(buf) >= 4:
			binary.LittleEndian.PutUint32(buf, written)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.Server.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		switch {
		case g == 1 && o == 1 && len(data) >= 2:
			value = binary.LittleEndian.Uint16(data)
			return ads.NoError
		case g == 1 && o == 5 && len(data) >= 4:
			written = binary.LittleEndian.Uint32(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.AddSymbol(server.Symbol{Name: "MAIN.nValue", IndexGroup: 1, IndexOffset: 1, Size: 2, DataType: ads.DtInt16, Type: "INT"})
	goSrv.AddSymbol(server.Symbol{Name: "MAIN.nCounter", IndexGroup: 1, IndexOffset: 5, Size: 4, DataType: ads.DtUInt32, Type: "UDINT"})
	goSrv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := goSrv.Start(); err != nil {
		t.Fatalf("go server start: %v", err)
	}
	t.Cleanup(goSrv.Stop)

	env := append(os.Environ(),
		"AmsRouter__LoopbackIP=127.0.0.1",
		fmt.Sprintf("AmsRouter__LoopbackPort=%d", routerPort),
	)
	if root := filepath.Dir(dotnet); os.Getenv("DOTNET_ROOT") == "" {
		env = append(env, "DOTNET_ROOT="+root)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, dotnet, dll, testNetId, strconv.Itoa(sumGoSrvPort))
	cmd.Env = env
	cmd.Stderr = os.Stderr // surface C# startup errors in the test log
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("SumClient: %v\noutput:\n%s", err, out)
	}

	// Expected conversation (the host writes 0x1234 / 0xDEADBEEF):
	//   SUMREAD 0 77 0
	//   SUMWRITE 0
	//   SUMREAD2 0 4660 3735928559
	//   DONE
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := []string{
		"SUMREAD 0 77 0",
		"SUMWRITE 0",
		"SUMREAD2 0 4660 3735928559",
		"DONE",
	}
	if len(lines) != len(want) {
		t.Fatalf("SumClient printed %d lines, want %d:\n%s", len(lines), len(want), out)
	}
	for i, w := range want {
		if got := strings.TrimRight(lines[i], "\r"); got != w {
			t.Errorf("line %d = %q, want %q", i+1, got, w)
		}
	}
	t.Log("sum command interop OK (official client -> go router -> go server)")
}
