package interop

import (
	"bufio"
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// discoveryPort is the fixed UDP port of the UdpDisco interop host.
const discoveryPort = 25098

// TestUdpDiscoveryInterop drives the UdpDisco C# host to check the
// discovery codec in both directions:
//
//   - Go → host: the Go codec sends a ServerInfo request; the host parses
//     it (header per the official native layout, strings via the official
//     StringMarshaler) and prints what it saw.
//   - host → Go: the host answers with tags built from the official
//     UdpDiscoveryTagFactory; the Go codec must parse them.
func TestUdpDiscoveryInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	discoDll := buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "UdpDisco"), "UdpDisco.csproj", "UdpDisco.dll")

	cmd := exec.Command(dotnet, discoDll, strconv.Itoa(discoveryPort))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start UdpDisco host: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- strings.TrimSpace(sc.Text())
		}
	}()

	select {
	case l := <-lines:
		if l != "READY" {
			t.Fatalf("host first line = %q, want READY", l)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("UdpDisco host did not print READY within 30s")
	}

	// --- Go → host: send a ServerInfo request ---
	senderNetID, err := ams.ParseNetId(testNetId)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	req := &adsutility.Message{
		InvokeID:  1234,
		ServiceID: adsutility.ServiceServerInfo,
		Address:   adsutility.Address{NetID: senderNetID, Port: 48898},
		Tags: []adsutility.Tag{
			adsutility.StringTag(adsutility.TagComputerName, "GoSender"),
			adsutility.NetIDTag(senderNetID),
		},
	}
	data, err := adsutility.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	pc, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(discoveryPort)))
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	defer pc.Close()
	if err := pc.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := pc.Write(data); err != nil {
		t.Fatalf("write request: %v", err)
	}

	// --- host → Go: read and parse the official-tagged response ---
	buf := make([]byte, 4096)
	n, err := pc.Read(buf)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	resp, err := adsutility.Unmarshal(buf[:n])
	if err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.Response || resp.ServiceID != adsutility.ServiceServerInfo {
		t.Errorf("header = (response %v, service %d), want (true, ServerInfo)",
			resp.Response, resp.ServiceID)
	}
	if resp.InvokeID != 1234 {
		t.Errorf("invoke id = %d, want 1234", resp.InvokeID)
	}
	if code, ok := resp.ResultCode(); !ok || code != 0 {
		t.Errorf("result = (%d, %v), want (0, true)", code, ok)
	}
	netID, ok := resp.NetID()
	if !ok || netID.String() != "10.9.8.7.1.1" {
		t.Errorf("NetId tag = (%v, %v), want 10.9.8.7.1.1", netID, ok)
	}
	name, ok := resp.StringTag(adsutility.TagRouteName)
	if !ok || name != "UdpDiscoHost" {
		t.Errorf("route name = (%q, %v), want UdpDiscoHost", name, ok)
	}
	vTag, ok := resp.Tag(adsutility.TagTcVersion)
	// 4024 = 0x0FB8 → little-endian build bytes B8 0F.
	if !ok || !bytes.Equal(vTag.Value, []byte{3, 1, 0xB8, 0x0F}) {
		t.Errorf("TcVersion tag = (%x, %v), want 0301b80f", vTag.Value, ok)
	}

	// --- host: assert what it parsed from the Go request ---
	seen := map[string]string{}
	var tagLines []string
	deadline := time.After(10 * time.Second)
collect:
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				break collect
			}
			if l == "DONE" {
				break collect
			}
			k, v, _ := strings.Cut(l, "=")
			if k == "TAG" {
				tagLines = append(tagLines, l)
				continue
			}
			seen[k] = v
		case <-deadline:
			t.Fatal("timeout waiting for host output")
		}
	}

	for key, want := range map[string]string{
		"COOKIE":   "71146603",
		"INVOKEID": "1234",
		"SERVICE":  "1",
		"RESPONSE": "false",
		"NETID":    testNetId,
		"TAGCOUNT": "2",
		"TEXT":     "GoSender", // official StringMarshaler decoded the Go string tag
		"NETIDTAG": testNetId,
	} {
		if seen[key] != want {
			t.Errorf("host parsed %s = %q, want %q (all output: %v)", key, seen[key], want, seen)
		}
	}
	if len(tagLines) != 2 {
		t.Errorf("host saw %d tags, want 2 (%v)", len(tagLines), tagLines)
	}
	t.Log("UdpDisco interop OK (both directions)")
}
