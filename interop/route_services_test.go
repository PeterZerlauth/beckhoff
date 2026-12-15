package interop

import (
	"bufio"
	"errors"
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

// Ports and NetId of the official-router route-service scenario
// (TestOfficialRouterRouteServices).
const (
	routeDiscoNetId        = "192.168.1.31.1.1"
	routeDiscoTcpPort      = 48990
	routeDiscoLoopbackPort = 48989
	routeDiscoUdpPort      = 48991
)

// TestOfficialRouterRouteServices checks how the official managed router
// (TwinCAT.Ads.TcpRouter 7.0.453) treats the AMS/UDP route-management
// services (AddRoute, DeleteRoute, ReadRoutes).
//
// Empirical finding (2026-12): the managed router binds no UDP socket at
// all — it stores the configured discovery port but never listens on it —
// so no UDP discovery service gets an answer, not even ServerInfo, and
// routes can only be managed through the in-memory IAmsRouter API. UDP
// route management belongs to the native TwinCAT router that XAE uses. The
// Go router behaves the same for the route services (it stays silent; see
// router.TestRouterDiscoveryIgnoresRouteServices) and additionally answers
// ServerInfo.
//
// This test pins the official behavior: if a future package version starts
// answering UDP route services, the test fails and the Go router should
// grow the matching handlers.
func TestOfficialRouterRouteServices(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	hostDll := buildCSharpProject(t, dotnet,
		filepath.Join("csharp", "RouteDiscoHost"), "RouteDiscoHost.csproj", "RouteDiscoHost.dll")

	cmd := exec.Command(dotnet, hostDll, routeDiscoNetId,
		strconv.Itoa(routeDiscoTcpPort), strconv.Itoa(routeDiscoLoopbackPort),
		strconv.Itoa(routeDiscoUdpPort))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start RouteDiscoHost: %v", err)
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
		if l != "ROUTER-READY" {
			t.Fatalf("host first line = %q, want ROUTER-READY", l)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("RouteDiscoHost did not print ROUTER-READY within 60s")
	}

	// Liveness control: the official router must accept connections on its
	// loopback port, so UDP silence cannot be explained by a dead router.
	conn, err := net.DialTimeout("tcp",
		net.JoinHostPort("127.0.0.1", strconv.Itoa(routeDiscoLoopbackPort)), 5*time.Second)
	if err != nil {
		t.Fatalf("official router not listening on the loopback port: %v", err)
	}
	_ = conn.Close()

	senderNetID, err := ams.ParseNetId(testNetId)
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	routeNetID, err := ams.ParseNetId("192.168.1.50.1.1")
	if err != nil {
		t.Fatalf("parse route netid: %v", err)
	}
	cases := []struct {
		name string
		req  *adsutility.Message
	}{
		{
			"ServerInfo",
			&adsutility.Message{
				InvokeID:  1,
				ServiceID: adsutility.ServiceServerInfo,
				Address:   adsutility.Address{NetID: senderNetID, Port: 48898},
			},
		},
		{
			"AddRoute",
			&adsutility.Message{
				InvokeID:  2,
				ServiceID: adsutility.ServiceAddRoute,
				Address:   adsutility.Address{NetID: senderNetID, Port: 48898},
				Tags: []adsutility.Tag{
					adsutility.NetIDTag(routeNetID),
					{ID: adsutility.TagIPAddress, Value: []byte{192, 168, 1, 50}},
					adsutility.StringTag(adsutility.TagRouteName, "InteropRoute"),
					{ID: adsutility.TagMaxFragment, Value: []byte{0x00, 0x0C, 0x00, 0x00}},
					{ID: adsutility.TagTemporary, Value: []byte{0, 0, 0, 0}},
				},
			},
		},
		{
			"ReadRoutes",
			&adsutility.Message{
				InvokeID:  3,
				ServiceID: adsutility.ServiceReadRoutes,
				Address:   adsutility.Address{NetID: senderNetID, Port: 48898},
			},
		},
		{
			"DeleteRoute",
			&adsutility.Message{
				InvokeID:  4,
				ServiceID: adsutility.ServiceDeleteRoute,
				Address:   adsutility.Address{NetID: senderNetID, Port: 48898},
				Tags:      []adsutility.Tag{adsutility.StringTag(adsutility.TagRouteName, "InteropRoute")},
			},
		},
	}

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: routeDiscoUdpPort}

	for _, tc := range cases {
		data, err := adsutility.Marshal(tc.req)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		// The deadline covers writes as well as reads: give the write a
		// generous window, then shorten it for the silence check.
		if err := pc.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatalf("set write deadline for %s: %v", tc.name, err)
		}
		if _, err := pc.WriteTo(data, dst); err != nil {
			t.Fatalf("write %s: %v", tc.name, err)
		}
		if err := pc.SetDeadline(time.Now().Add(600 * time.Millisecond)); err != nil {
			t.Fatalf("set read deadline for %s: %v", tc.name, err)
		}
		buf := make([]byte, 4096)
		n, _, err := pc.ReadFrom(buf)
		if err == nil {
			resp, merr := adsutility.Unmarshal(buf[:n])
			if merr != nil {
				t.Errorf("%s answered with %d undecodable bytes, want silence", tc.name, n)
				continue
			}
			t.Errorf("%s answered: service %d response %v (%d bytes), want silence",
				tc.name, resp.ServiceID, resp.Response, n)
			continue
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Errorf("%s: unexpected read error: %v", tc.name, err)
		}
	}
	t.Log("official managed router silent on all UDP discovery services (route services and ServerInfo)")
}
