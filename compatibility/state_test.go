package compatibility

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

// stateGoSrvPort is the AMS port of the Go server in the state-change scenario.
const stateGoSrvPort = 25100

// TestStateChangeInterop verifies the device state-change notification
// against the official C# client: the host subscribes to AdsStateChanged
// (which registers a device notification on the reserved device-state group),
// the test changes the server state through a real WriteControl, and the host
// must receive the pushed state.
func TestStateChangeInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	dll := buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "StateClient"), "StateClient.csproj", "StateClient.dll")

	// The router reads settings.json from the working directory.
	work := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "StateInteropRouter",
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

	// Go server fixture: a plain server at the default state (STATE_RUN).
	goSrv := server.NewServer(stateGoSrvPort, "StateInteropServer")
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

	// The host waits for exactly this state change.
	const (
		wantState  = ads.STATE_CONFIG
		wantDevice = uint16(0x1234)
		wantLine   = "STATE 15 4660" // STATE_CONFIG and 0x1234 in decimal
	)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, dotnet, dll, testNetId,
		strconv.Itoa(stateGoSrvPort),
		strconv.Itoa(int(wantState)),
		strconv.Itoa(int(wantDevice)))
	cmd.Env = env
	cmd.Stderr = os.Stderr // surface C# startup errors in the test log
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start StateClient: %v", err)
	}

	scanner := bufio.NewScanner(stdout)

	// The host registers the state notification before printing SUBSCRIBED.
	if !scanner.Scan() {
		t.Fatalf("StateClient: %v (want SUBSCRIBED)", scanner.Err())
	}
	if got := strings.TrimRight(scanner.Text(), "\r"); got != "SUBSCRIBED" {
		t.Fatalf("StateClient first line = %q, want SUBSCRIBED", got)
	}

	// Change the state through a real WriteControl (the official request
	// layout: state and device word in one request).
	goCli := client.NewClient()
	goCli.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	goCli.SetTimeout(3 * time.Second)
	if err := goCli.Connect(testNetId, stateGoSrvPort); err != nil {
		t.Fatalf("connect control client: %v", err)
	}
	defer goCli.Close()
	if err := goCli.WriteControl(ams.StateInfo{AdsState: wantState, DeviceState: wantDevice}); err != nil {
		t.Fatalf("WriteControl: %v", err)
	}

	// The pushed state must arrive and the host must exit cleanly.
	if !scanner.Scan() {
		t.Fatalf("StateClient: %v (want %q)", scanner.Err(), wantLine)
	}
	if got := strings.TrimRight(scanner.Text(), "\r"); got != wantLine {
		t.Errorf("StateClient printed %q, want %q", got, wantLine)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("StateClient: %v", err)
	}
	t.Log("state change interop OK (official client receives go server state pushes)")
}
