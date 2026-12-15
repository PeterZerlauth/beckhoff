package main

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/ams"
)

const cliSettings = `{
  "AmsRouter": {
    "Name": "TestRouter",
    "RemoteConnections": [
      {
        "Name": "plc-1",
        "Address": "10.0.0.2",
        "NetId": "10.0.0.2.1.1",
        "Type": "TCP_IP"
      }
    ]
  }
}`

// writeCLISettings stores content as a temporary settings file and returns
// its path.
func writeCLISettings(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	return path
}

// runCLI executes run and captures the streams and the exit code.
func runCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func TestUsage(t *testing.T) {
	_, stderr, code := runCLI(t)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(stderr, "Usage") {
		t.Fatalf("stderr = %q, want usage text", stderr)
	}
	stdout, _, code := runCLI(t, "help")
	if code != 0 || !strings.Contains(stdout, "discover") {
		t.Fatalf("help: code=%d stdout=%q", code, stdout)
	}
}

func TestUnknownCommand(t *testing.T) {
	_, stderr, code := runCLI(t, "frobnicate")
	if code != 2 || !strings.Contains(stderr, "unknown command") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestListCommand(t *testing.T) {
	path := writeCLISettings(t, cliSettings)
	stdout, _, code := runCLI(t, "list", "-file", path)
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if !strings.Contains(stdout, "plc-1\t10.0.0.2\t10.0.0.2.1.1\tTCP_IP") {
		t.Fatalf("stdout = %q, want the route line", stdout)
	}
}

func TestAddEditRemoveRoundTrip(t *testing.T) {
	path := writeCLISettings(t, cliSettings)

	stdout, _, code := runCLI(t, "add", "-file", path,
		"-timeout", "10", "-max-fragment", "3072",
		"plc-5", "10.0.0.5", "10.0.0.5.1.1")
	if code != 0 {
		t.Fatalf("add: code=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, `added route "plc-5"`) {
		t.Fatalf("add stdout = %q", stdout)
	}
	routes, err := loadRoutes(path)
	if err != nil {
		t.Fatalf("load after add: %v", err)
	}
	var added *adsutility.Route
	for i := range routes {
		if routes[i].Name == "plc-5" {
			added = &routes[i]
		}
	}
	if added == nil || added.Timeout != 10 || added.MaxFragment != 3072 || added.Type != "TCP_IP" {
		t.Fatalf("added route missing from file: %+v", routes)
	}

	if _, _, code := runCLI(t, "edit", "-file", path,
		"-address", "10.0.0.55", "-timeout", "30", "plc-5"); code != 0 {
		t.Fatalf("edit: code=%d", code)
	}
	routes, err = loadRoutes(path)
	if err != nil {
		t.Fatalf("load after edit: %v", err)
	}
	for _, route := range routes {
		if route.Name == "plc-5" {
			if route.Address != "10.0.0.55" || route.Timeout != 30 {
				t.Fatalf("edited route = %+v", route)
			}
			if route.MaxFragment != 3072 {
				t.Fatalf("edit lost untouched field: %+v", route)
			}
			return
		}
	}
	t.Fatal("plc-5 vanished after edit")
}

func TestAddValidation(t *testing.T) {
	path := writeCLISettings(t, cliSettings)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"missing netid argument", []string{"add", "-file", path, "plc-9", "10.0.0.9"}, "usage"},
		{"bad netid", []string{"add", "-file", path, "plc-9", "10.0.0.9", "bogus"}, "netid"},
		{"duplicate name", []string{"add", "-file", path, "plc-1", "10.0.0.9", "10.0.0.9.1.1"}, "already exists"},
		{"flags out of range", []string{"add", "-file", path, "-flags", "70000", "plc-9", "10.0.0.9", "10.0.0.9.1.1"}, "out of range"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, stderr, code := runCLI(t, testCase.args...)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if !strings.Contains(stderr, testCase.want) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, testCase.want)
			}
		})
	}
}

func TestRemoveCommand(t *testing.T) {
	path := writeCLISettings(t, cliSettings)
	if _, _, code := runCLI(t, "remove", "-file", path, "plc-1"); code != 0 {
		t.Fatalf("remove: code=%d", code)
	}
	routes, err := loadRoutes(path)
	if err != nil {
		t.Fatalf("load after remove: %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("routes after remove = %+v, want empty", routes)
	}
	if _, stderr, code := runCLI(t, "remove", "-file", path, "plc-1"); code != 1 || !strings.Contains(stderr, "not found") {
		t.Fatalf("second remove: code=%d stderr=%q", code, stderr)
	}
}

// startFakeRouter starts a UDP responder that answers ServerInfo requests
// with the given NetId and computer name, and returns its address.
func startFakeRouter(t *testing.T, netID ams.NetId, computerName string) string {
	t.Helper()
	packetConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = packetConn.Close() })
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, from, err := packetConn.ReadFrom(buffer)
			if err != nil {
				return
			}
			request, err := adsutility.Unmarshal(buffer[:n])
			if err != nil || request.Response || request.ServiceID != adsutility.ServiceServerInfo {
				continue
			}
			response, err := adsutility.Marshal(&adsutility.Message{
				InvokeID:  request.InvokeID,
				ServiceID: adsutility.ServiceServerInfo,
				Response:  true,
				Tags: []adsutility.Tag{
					adsutility.NetIDTag(netID),
					adsutility.StringTag(adsutility.TagComputerName, computerName),
				},
			})
			if err != nil {
				return
			}
			if _, err := packetConn.WriteTo(response, from); err != nil {
				return
			}
		}
	}()
	return packetConn.LocalAddr().String()
}

func TestDiscoverCommand(t *testing.T) {
	netID, err := ams.ParseNetId("10.0.0.7.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	address := startFakeRouter(t, netID, "fake-router")
	stdout, _, code := runCLI(t, "discover", "-address", address, "-timeout", "500ms")
	if code != 0 {
		t.Fatalf("discover: code=%d", code)
	}
	if !strings.Contains(stdout, "10.0.0.7.1.1") || !strings.Contains(stdout, "fake-router") {
		t.Fatalf("stdout = %q, want the fake router", stdout)
	}
}

func TestProbeCommand(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	_, portString, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}

	stdout, _, code := runCLI(t, "probe", "-port", portString, "127.0.0.1")
	if code != 0 {
		t.Fatalf("probe: code=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "reachable") {
		t.Fatalf("stdout = %q, want reachable", stdout)
	}

	// A closed port fails with exit code 1.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedPort := closed.Addr().String()
	_ = closed.Close()
	_, closedPortString, err := net.SplitHostPort(closedPort)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if _, stderr, code := runCLI(t, "probe", "-port", closedPortString, "-timeout", "500ms", "127.0.0.1"); code != 1 || !strings.Contains(stderr, "unreachable") {
		t.Fatalf("closed-port probe: code=%d stderr=%q", code, stderr)
	}
}

func TestProbeFromSettingsFile(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()
	_, portString, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	settings := `{"AmsRouter": {"RemoteConnections": [{"Name": "r", "Address": "127.0.0.1", "NetId": "127.0.0.1.1.1"}]}}`
	path := writeCLISettings(t, settings)
	stdout, _, code := runCLI(t, "probe", "-file", path, "-port", portString)
	if code != 0 {
		t.Fatalf("settings probe: code=%d stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "127.0.0.1") || !strings.Contains(stdout, "reachable") {
		t.Fatalf("stdout = %q, want the route target reachable", stdout)
	}
}

func BenchmarkCLIList(b *testing.B) {
	path := filepath.Join(b.TempDir(), "settings.json")
	content := `{"AmsRouter": {"RemoteConnections": [`
	for i := range 20 {
		if i > 0 {
			content += ","
		}
		content += `{"Name": "plc-` + strconv.Itoa(i) + `", "Address": "10.0.0.` +
			strconv.Itoa(i) + `", "NetId": "10.0.0.` + strconv.Itoa(i) + `.1.1", "Type": "TCP_IP"}`
	}
	content += `]}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		b.Fatalf("write: %v", err)
	}
	var discard io.Writer = io.Discard
	b.ResetTimer()
	for b.Loop() {
		if code := run([]string{"list", "-file", path}, discard, discard); code != 0 {
			b.Fatalf("list: code=%d", code)
		}
	}
}
