// Package interop contains the cross-stack tests: the Go stack against the
// official Beckhoff C# ADS stack. The C# counterpart is the harness under
// csharp/RouterInterop; the test builds it with the local .NET SDK and skips
// when no SDK is available.
//
// Fixed ports (router 48994, C# server 25094, Go server 25093): never run
// this suite concurrently with another test suite.
package interop

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
)

const (
	testNetId     = "192.168.1.20.1.1"
	routerPort    = 48994
	csharpSrvPort = 25094
	goSrvPort     = 25093
)

func TestRouterInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	harnessDll := buildHarness(t, dotnet)

	// The router reads settings.json from the working directory.
	work := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "InteropRouter",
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

	// Go server: raw uint16 on (1,1) plus the symbol the notification
	// scenario subscribes to.
	goSrv := server.NewSymbolicServer(goSrvPort, "InteropServer")
	var value uint16 = 77 // only touched from callbacks, which the server serialises
	goSrv.Server.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		if g == 1 && o == 1 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, value)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.Server.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		if g == 1 && o == 1 && len(data) >= 2 {
			value = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.AddSymbol(server.Symbol{Name: "MAIN.nValue", IndexGroup: 1, IndexOffset: 1, Size: 2, DataType: ads.DtInt16, Type: "INT"})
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
	cs := func(args ...string) *exec.Cmd {
		c := exec.Command(dotnet, append([]string{harnessDll}, args...)...)
		c.Env = env
		return c
	}

	// --- Scenario 1: Go client -> Go router -> C# server ----------------
	//
	// The harness blocks in ConnectServerAndWaitAsync (it only returns on
	// disconnect), so readiness is detected the Go way: a raw read succeeds
	// once the router has the C# server's route.
	//
	// ReadDeviceInfo is deliberately not sent to the C# server: the
	// harness's default ServerVersion is Version{} (Build=-1), which the
	// official AdsVersionConverter rejects — the server survives but never
	// answers. Raw index-group reads are unaffected.
	csSrv := cs("server", fmt.Sprint(csharpSrvPort), "InteropServer")
	csSrv.Stderr = os.Stderr // surface C# startup errors in the test log
	if err := csSrv.Start(); err != nil {
		t.Fatalf("csharp server start: %v", err)
	}
	t.Cleanup(func() { _ = csSrv.Process.Kill() })

	gc := client.NewClient()
	gc.SetTimeout(5 * time.Second)
	gc.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := gc.Connect(testNetId, csharpSrvPort); err != nil {
		t.Fatalf("connect to C# server: %v", err)
	}

	buf := make([]byte, 2)
	deadline := time.Now().Add(30 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		gc.SetTimeout(time.Second)
		if err := gc.Read(1, 1, buf); err == nil {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatal("C# server did not become reachable within 30s")
	}
	if v := binary.LittleEndian.Uint16(buf); v != 42 {
		t.Errorf("C# server initial value = %d, want 42", v)
	}
	if err := gc.Write(1, 1, []byte{0x39, 0x00}); err != nil {
		t.Fatalf("write C# server: %v", err)
	}
	if err := gc.Read(1, 1, buf); err != nil {
		t.Fatalf("read C# server after write: %v", err)
	}
	if v := binary.LittleEndian.Uint16(buf); v != 57 {
		t.Errorf("C# server value after write = %d, want 57", v)
	}
	t.Log("scenario 1 OK (go -> router -> c# server)")

	// --- Scenario 1b: the C# server survives a peer-closed note ---------
	//
	// Closing gc makes the Go router announce the disconnect to the C#
	// server (ams.AmsTcpCmdPeerClosedNote, 0x1004 — an unassigned slot in
	// the reserved router-note space). Official stacks consume unknown-but-
	// valid note frames and ignore them; a note on 0x1001 (Router
	// Notification) would desynchronise their frame stream and kill the
	// connection. A fresh client must still reach the C# server.
	_ = gc.Close()
	reachable := false
	var afterNote uint16
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !reachable {
		g := client.NewClient()
		g.SetTimeout(2 * time.Second)
		g.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
		if err := g.Connect(testNetId, csharpSrvPort); err == nil {
			if err := g.Read(1, 1, buf); err == nil {
				afterNote = binary.LittleEndian.Uint16(buf)
				reachable = true
			}
		}
		_ = g.Close()
		if !reachable {
			time.Sleep(250 * time.Millisecond)
		}
	}
	if !reachable {
		t.Fatal("C# server route died after the peer-closed note")
	}
	if afterNote != 57 {
		t.Errorf("C# server value after note = %d, want 57", afterNote)
	}
	t.Log("scenario 1b OK (c# server survived the peer-closed note)")

	// --- Scenario 2: C# client -> Go router -> Go server ----------------
	cc := cs("client", testNetId, fmt.Sprint(goSrvPort))
	out, err := cc.CombinedOutput()
	if err != nil {
		t.Fatalf("c# client: %v (output: %s)", err, out)
	}
	if !strings.Contains(string(out), "READ 0 77") || !strings.Contains(string(out), "WRITE 0 57") {
		t.Errorf("c# client read/write mismatch: %s", out)
	}
	t.Log("scenario 2 OK (c# -> router -> go server)")

	// --- Scenario 3: C# notification on a Go-server symbol --------------
	//
	// The harness registers with dataSize=2, so watch the INT symbol
	// MAIN.nValue (2 bytes at (1,1)) — a sample size the server's
	// callbacks accept. The Go trigger write must fire the push.
	nc := cs("notify", testNetId, fmt.Sprint(goSrvPort), "MAIN.nValue")
	nc.Stderr = os.Stderr // surface C# errors in the test log
	ncOut, err := nc.StdoutPipe()
	if err != nil {
		t.Fatalf("notify stdout: %v", err)
	}
	if err := nc.Start(); err != nil {
		t.Fatalf("notify start: %v", err)
	}
	t.Cleanup(func() { _ = nc.Process.Kill() })

	notifReg := make(chan struct{}, 1)
	notifDone := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(ncOut)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "NOTIF-REGISTERED") {
				select {
				case notifReg <- struct{}{}:
				default:
				}
			}
			if strings.HasPrefix(line, "NOTIFIED") {
				select {
				case notifDone <- line:
				default:
				}
				return
			}
		}
	}()
	select {
	case <-notifReg:
	case <-time.After(30 * time.Second):
		t.Fatal("C# notification did not register")
	}

	// Give the registration a moment to land, then trigger it.
	time.Sleep(300 * time.Millisecond)
	gc3 := client.NewClient()
	gc3.SetTimeout(5 * time.Second)
	gc3.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", routerPort))
	if err := gc3.Connect(testNetId, goSrvPort); err != nil {
		t.Fatalf("connect trigger client: %v", err)
	}
	defer gc3.Close()
	if err := gc3.WriteByName("MAIN.nValue", []byte{0x2A, 0x00}); err != nil {
		t.Fatalf("trigger write: %v", err)
	}
	select {
	case line := <-notifDone:
		t.Log("scenario 3 OK:", line)
	case <-time.After(8 * time.Second):
		t.Fatal("C# notification never arrived")
	}
}

// findDotnet locates the dotnet binary, preferring PATH over ~/.dotnet.
func findDotnet() string {
	if p, err := exec.LookPath("dotnet"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".dotnet", "dotnet")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// buildHarness copies the C# harness into a temp directory and builds it
// Release, returning the path of the built RouterInterop.dll.
func buildHarness(t *testing.T, dotnet string) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("csharp", "RouterInterop"))
	if err != nil {
		t.Fatalf("harness path: %v", err)
	}
	dst := t.TempDir()
	if err := os.MkdirAll(dst, 0o777); err != nil {
		t.Fatalf("harness dir: %v", err)
	}
	for _, f := range []string{"Program.cs", "RouterInterop.csproj"} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatalf("read harness %s: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(dst, f), data, 0o666); err != nil {
			t.Fatalf("copy harness %s: %v", f, err)
		}
	}
	cmd := exec.Command(dotnet, "build", filepath.Join(dst, "RouterInterop.csproj"), "-c", "Release", "--nologo", "-v", "q")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build C# harness: %v\n%s", err, out)
	}
	matches, err := filepath.Glob(filepath.Join(dst, "bin", "Release", "net*", "RouterInterop.dll"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("harness dll not found after build (%d matches, err %v)", len(matches), err)
	}
	return matches[0]
}
