// Package interop contains the cross-stack tests: the Go stack against the
// official Beckhoff C# ADS stack. The counterparts are the harness under
// csharp/RouterInterop, the official-router host under csharp/OfficialRouter,
// the UDP discovery host under csharp/UdpDisco, the sum-command client host
// under csharp/SumClient and the state-change client host under
// csharp/StateClient; the tests build them with the local .NET SDK and skip
// when no SDK is available. The official C++ stack (AdsLib) is a standalone
// pure-C++ project under benchmark/cpp/ (see its README): its scenarios run
// manually against a running Go router/server, not from this suite.
//
// Fixed ports (router 48994, C# server 25094, Go server 25093; official
// router 48993/48992 with Go server 25092 and C# server 25091; UDP
// discovery host 25098; sum-command Go server 25099; state-change Go server
// 25100): never run this suite concurrently with another test suite.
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

// Ports and NetId of the official-router scenarios (TestOfficialRouterInterop).
const (
	officialNetId        = "192.168.1.30.1.1"
	officialTcpPort      = 48993
	officialLoopbackPort = 48992
	officialGoSrvPort    = 25092
	officialCsSrvPort    = 25091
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
	// ReadWrite (0x09): official write-then-read semantics — apply the
	// write, then answer with the new value.
	goSrv.Server.OnReadWrite = func(g, o uint32, readData, writeData []byte) ads.ErrorCode {
		if g == 1 && o == 1 {
			if len(writeData) >= 2 {
				value = binary.LittleEndian.Uint16(writeData)
			}
			if len(readData) >= 2 {
				binary.LittleEndian.PutUint16(readData, value)
				return ads.NoError
			}
			return ads.DeviceInvalidSize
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

	// ReadWrite (0x09): the official write-then-read command in one
	// request — the response carries the post-write value, which only a
	// server that wrote before reading can return correctly.
	rwBuf := make([]byte, 2)
	if err := gc.ReadWrite(1, 1, rwBuf, []byte{0x5D, 0x00}); err != nil {
		t.Fatalf("readwrite C# server: %v", err)
	}
	if v := binary.LittleEndian.Uint16(rwBuf); v != 93 {
		t.Errorf("C# server readwrite value = %d, want 93", v)
	}
	t.Log("scenario 1 OK (go -> router -> c# server, incl. readwrite)")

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
	if afterNote != 93 {
		t.Errorf("C# server value after note = %d, want 93", afterNote)
	}
	t.Log("scenario 1b OK (c# server survived the peer-closed note)")

	// --- Scenario 2: C# client -> Go router -> Go server ----------------
	cc := cs("client", testNetId, fmt.Sprint(goSrvPort))
	out, err := cc.CombinedOutput()
	if err != nil {
		t.Fatalf("c# client: %v (output: %s)", err, out)
	}
	if !strings.Contains(string(out), "READ 0 77") ||
		!strings.Contains(string(out), "WRITE 0 57") ||
		!strings.Contains(string(out), "READWRITE 93") {
		t.Errorf("c# client read/write mismatch: %s", out)
	}
	t.Log("scenario 2 OK (c# -> router -> go server, incl. readwrite)")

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

// TestOfficialRouterInterop verifies the Go stack against the official
// Beckhoff AmsTcpIpRouter (TwinCAT.Ads.TcpRouter 7.0.453): scenario A drives
// a C# client through the official router into the Go router and server,
// scenario B drives a Go client through the official router into the C#
// server. Both share one official-initiated router-to-router link, adopted
// by source IP on the Go side — the official's no-handshake model.
//
// Test-only same-machine topology: the official router binds its external
// tcpPort on every active IP and keeps one route per NetId, so production
// runs the two routers on separate machines. Here the Go router binds the
// same port number on the loopback alias 127.0.0.2 — an address the
// official's active-IP list does not include — so both fit on one host.
func TestOfficialRouterInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	harnessDll := buildHarness(t, dotnet)
	officialDll := buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "OfficialRouter"), "OfficialRouter.csproj", "OfficialRouter.dll")

	// The router reads settings.json from the working directory. The remote
	// address is 127.0.0.1 because the official dials from the loopback
	// source; IP-match adoption keys on that source IP. OfficialPeer keeps
	// any Go-originated dial hello-less.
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
    "ListenAddress": "127.0.0.2",
    "RemoteConnections": [
      {
        "Name": "official",
        "Address": "127.0.0.1",
        "NetId": %q,
        "Type": "TCP_IP",
        "OfficialPeer": true
      }
    ]
  }
}`, testNetId, officialTcpPort, officialNetId)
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

	goAddr := fmt.Sprintf("127.0.0.2:%d", officialTcpPort)

	// Go server: the scenario A target (raw uint16 on (1,1), init 77).
	goSrv := server.NewServer(officialGoSrvPort, "InteropGoServer")
	var goValue uint16 = 77 // only touched from callbacks, which the server serialises
	goSrv.OnRead = func(g, o uint32, buf []byte) ads.ErrorCode {
		if g == 1 && o == 1 && len(buf) >= 2 {
			binary.LittleEndian.PutUint16(buf, goValue)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		if g == 1 && o == 1 && len(data) >= 2 {
			goValue = binary.LittleEndian.Uint16(data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	// ReadWrite (0x09): the harness client mode ends with the combined
	// write-then-read command, so the server must handle it.
	goSrv.OnReadWrite = func(g, o uint32, readData, writeData []byte) ads.ErrorCode {
		if g == 1 && o == 1 {
			if len(writeData) >= 2 {
				goValue = binary.LittleEndian.Uint16(writeData)
			}
			if len(readData) >= 2 {
				binary.LittleEndian.PutUint16(readData, goValue)
				return ads.NoError
			}
			return ads.DeviceInvalidSize
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.SetRouterAddress(goAddr)
	if err := goSrv.Start(); err != nil {
		t.Fatalf("go server start: %v", err)
	}
	t.Cleanup(goSrv.Stop)

	env := append(os.Environ(),
		"AmsRouter__LoopbackIP=127.0.0.1",
		fmt.Sprintf("AmsRouter__LoopbackPort=%d", officialLoopbackPort),
	)
	if root := filepath.Dir(dotnet); os.Getenv("DOTNET_ROOT") == "" {
		env = append(env, "DOTNET_ROOT="+root)
	}

	// Official router: one route — the Go router's NetId at 127.0.0.2. The
	// official dials it lazily at first use, at routeIP:its_own_tcpPort.
	off := exec.Command(dotnet, officialDll, officialNetId,
		fmt.Sprint(officialTcpPort), fmt.Sprint(officialLoopbackPort),
		testNetId, "127.0.0.2")
	off.Env = env
	off.Stderr = os.Stderr
	offOut, err := off.StdoutPipe()
	if err != nil {
		t.Fatalf("official stdout: %v", err)
	}
	if err := off.Start(); err != nil {
		t.Fatalf("official router start: %v", err)
	}
	t.Cleanup(func() { _ = off.Process.Kill() })
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(offOut)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "ROUTER-READY" {
				close(ready)
				return
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatal("official router did not print ROUTER-READY within 30s")
	}

	// C# server: the scenario B target. It registers with the official
	// router over its loopback listener (the AmsRouter__* env preset);
	// ConnectServerAndWaitAsync only returns on disconnect, so readiness has
	// no stdout signal — scenario B's retry loop absorbs the registration.
	csSrv := exec.Command(dotnet, harnessDll, "server",
		fmt.Sprint(officialCsSrvPort), "InteropServer")
	csSrv.Env = env
	csSrv.Stderr = os.Stderr
	if err := csSrv.Start(); err != nil {
		t.Fatalf("csharp server start: %v", err)
	}
	t.Cleanup(func() { _ = csSrv.Process.Kill() })

	// --- Scenario A: C# client -> official router -> Go router -> Go server
	//
	// The client's first request makes the official dial the configured Go
	// route; the Go router adopts the inbound link by source IP (127.0.0.1,
	// the loopback source of the official's dial). The retry loop absorbs
	// the cold dial. A partial run may have written 57 before failing (the
	// client mode ends with ReadWrite 93), so the initial read accepts 77
	// (fresh), 57 (previous attempt) or 93 (ReadWrite landed, response lost).
	deadline := time.Now().Add(30 * time.Second)
	for {
		cc := exec.Command(dotnet, harnessDll, "client", testNetId,
			fmt.Sprint(officialGoSrvPort))
		cc.Env = env
		out, err := cc.CombinedOutput()
		if err == nil &&
			strings.Contains(string(out), "WRITE 0 57") &&
			(strings.Contains(string(out), "READ 0 77") ||
				strings.Contains(string(out), "READ 0 57") ||
				strings.Contains(string(out), "READ 0 93")) {
			t.Log("scenario A OK (c# -> official -> router -> go server)")
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scenario A failed: %v (output: %s)", err, out)
		}
		time.Sleep(time.Second)
	}

	// --- Scenario B: Go client -> Go router -> official router -> C# server
	//
	// The Go router forwards over the link scenario A established — TCP is
	// bidirectional, and because the official keeps one route per NetId a
	// Go-originated dial cannot complete single-machine. The official
	// delivers frames addressed to its own NetId to loopback-registered
	// servers. The retry loop absorbs the C# server's registration.
	var gc *client.Client
	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		g := client.NewClient()
		g.SetTimeout(5 * time.Second)
		g.SetRouterAddress(goAddr)
		if err := g.Connect(officialNetId, officialCsSrvPort); err == nil {
			gc = g
			break
		}
		_ = g.Close()
		time.Sleep(500 * time.Millisecond)
	}
	if gc == nil {
		t.Fatal("C# server not reachable through the official router within 30s")
	}
	defer gc.Close()

	buf := make([]byte, 2)
	if err := gc.Read(1, 1, buf); err != nil {
		t.Fatalf("read C# server via official: %v", err)
	}
	if v := binary.LittleEndian.Uint16(buf); v != 42 {
		t.Errorf("C# server initial value = %d, want 42", v)
	}
	if err := gc.Write(1, 1, []byte{0x39, 0x00}); err != nil {
		t.Fatalf("write C# server via official: %v", err)
	}
	if err := gc.Read(1, 1, buf); err != nil {
		t.Fatalf("read C# server after write: %v", err)
	}
	if v := binary.LittleEndian.Uint16(buf); v != 57 {
		t.Errorf("C# server value after write = %d, want 57", v)
	}
	t.Log("scenario B OK (go -> router -> official -> c# server)")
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
	return buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "RouterInterop"), "RouterInterop.csproj", "RouterInterop.dll")
}

// buildCSharpProject copies a C# project's sources into a temp directory,
// builds it Release and returns the path of the built assembly. projectDir is
// relative to the test's working directory; csproj names its project file and
// dll the expected output assembly.
func buildCSharpProject(t *testing.T, dotnet, projectDir, csproj, dll string) string {
	t.Helper()
	src, err := filepath.Abs(projectDir)
	if err != nil {
		t.Fatalf("project path: %v", err)
	}
	dst := t.TempDir()
	if err := os.MkdirAll(dst, 0o777); err != nil {
		t.Fatalf("project dir: %v", err)
	}
	for _, f := range []string{"Program.cs", csproj} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(dst, f), data, 0o666); err != nil {
			t.Fatalf("copy %s: %v", f, err)
		}
	}
	cmd := exec.Command(dotnet, "build", filepath.Join(dst, csproj), "-c", "Release", "--nologo", "-v", "q")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build %s: %v\n%s", csproj, err, out)
	}
	matches, err := filepath.Glob(filepath.Join(dst, "bin", "Release", "net*", dll))
	if err != nil || len(matches) != 1 {
		t.Fatalf("%s not found after build (%d matches, err %v)", dll, len(matches), err)
	}
	return matches[0]
}
