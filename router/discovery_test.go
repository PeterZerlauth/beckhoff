package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// startDiscoveryRouter brings up a router with the UDP discovery responder
// on a free port and returns the router, its NetId and the discovery port.
func startDiscoveryRouter(t *testing.T) (*Router, ams.NetId, int) {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	netid, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	port := freePort(t)

	r := NewRouter()
	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = netid.String()
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.UdpDiscoveryPort = port
	if err := r.start(cfg); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)
	return r, netid, port
}

func TestRouterDiscoveryServerInfo(t *testing.T) {
	_, netid, port := startDiscoveryRouter(t)

	// A ServerInfo request from the wire, answered by the responder.
	req := &discoMessage{
		InvokeID:  42,
		ServiceID: svcServerInfo,
		Address: discoAddress{
			NetID: ams.NetId{1, 2, 3, 4, 5, 6},
			Port:  48898,
		},
	}
	data, err := discoMarshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	if _, err := pc.WriteTo(data, dst); err != nil {
		t.Fatalf("write: %v", err)
	}

	_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	resp, err := discoUnmarshal(buf[:n])
	if err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}

	if !resp.Response || resp.ServiceID != svcServerInfo {
		t.Errorf("header = (response %v, service %d), want (true, ServerInfo)",
			resp.Response, resp.ServiceID)
	}
	if resp.InvokeID != req.InvokeID {
		t.Errorf("invoke id = %d, want %d", resp.InvokeID, req.InvokeID)
	}
	if resp.Address.NetID != netid || resp.Address.Port == 0 {
		t.Errorf("address = %+v, want netid %v with the TCP port", resp.Address, netid)
	}
	gotNetID, ok := resp.netID()
	if !ok || gotNetID != netid {
		t.Errorf("NetId tag = (%v, %v), want (%v, true)", gotNetID, ok, netid)
	}
	code, ok := resp.resultCode()
	if !ok || code != 0 {
		t.Errorf("result = (%d, %v), want (0, true)", code, ok)
	}
	if name, ok := resp.stringTag(tagComputerName); !ok || name == "" {
		t.Errorf("computer name = (%q, %v), want non-empty", name, ok)
	}
	if desc, ok := resp.stringTag(tagDescription); !ok || desc == "" {
		t.Errorf("description = (%q, %v), want non-empty", desc, ok)
	}
}

/* ===================== ROUTE MANAGEMENT ===================== */

// startRouteRouter brings up a router via Start() in a temp working
// directory — so route changes persist to settings.json — with UDP
// discovery enabled. The settings file carries an unknown top-level
// section (Logging) to verify persistence preserves fields the Config
// struct does not model. Returns the router, its NetId and the discovery
// port; the working directory is the temp dir for the test's duration.
func startRouteRouter(t *testing.T) (*Router, ams.NetId, int) {
	t.Helper()
	logger.GetLogger(t.TempDir(), 7)

	netid, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	tcpPort, discoPort := freePort(t), freePort(t)

	dir := t.TempDir()
	settings := fmt.Sprintf(
		`{"AmsRouter": {"Name": "TestRouter", "NetId": %q, "TcpPort": %d, "UdpDiscoveryPort": %d, "RemoteConnections": []}, "Logging": {"Level": 7}}`,
		netid.String(), tcpPort, discoPort)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o666); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	t.Chdir(dir)

	r := NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(r.Stop)
	return r, netid, discoPort
}

// deadDialSeam points outbound remote dials at a closed local port so a
// configured route whose link never comes up retries fast and Stop is not
// held by dial timeouts. Call it BEFORE starting the router: the restore
// cleanup must run after r.Stop (cleanups are LIFO), otherwise it races
// the still-dialing connect loops reading the seam.
func deadDialSeam(t *testing.T) {
	t.Helper()
	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return "127.0.0.1:1" }
	t.Cleanup(func() { remoteRouterAddress = orig })
}

// discoRoundTrip sends req to the router's discovery port and returns the
// decoded response.
func discoRoundTrip(t *testing.T, port int, req *discoMessage) *discoMessage {
	t.Helper()
	data, err := discoMarshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	if _, err := pc.WriteTo(data, dst); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	resp, err := discoUnmarshal(buf[:n])
	if err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

// addRouteRequest builds an AddRoute request for the given peer.
func addRouteRequest(invokeID int32, netid ams.NetId, ip []byte, name string) *discoMessage {
	tags := []discoTag{discoNetIDTag(netid), {ID: tagIPAddress, Value: ip}}
	if name != "" {
		tags = append(tags, discoStringTag(tagRouteName, name))
	}
	return &discoMessage{InvokeID: invokeID, ServiceID: svcAddRoute, Tags: tags}
}

// deleteRouteRequest builds a DeleteRoute request keyed by NetId and/or
// RouteName; empty arguments omit the respective tag.
func deleteRouteRequest(invokeID int32, netid ams.NetId, name string) *discoMessage {
	var tags []discoTag
	if netid != (ams.NetId{}) {
		tags = append(tags, discoNetIDTag(netid))
	}
	if name != "" {
		tags = append(tags, discoStringTag(tagRouteName, name))
	}
	return &discoMessage{InvokeID: invokeID, ServiceID: svcDeleteRoute, Tags: tags}
}

// mustResult checks the response header and result code.
func mustResult(t *testing.T, resp *discoMessage, req *discoMessage, svc discoServiceID, want int32) {
	t.Helper()
	if !resp.Response || resp.ServiceID != svc {
		t.Fatalf("header = (response %v, service %d), want (true, %d)",
			resp.Response, resp.ServiceID, svc)
	}
	if resp.InvokeID != req.InvokeID {
		t.Fatalf("invoke id = %d, want %d", resp.InvokeID, req.InvokeID)
	}
	if code, ok := resp.resultCode(); !ok || code != want {
		t.Fatalf("result = (%d, %v), want (%d, true)", code, ok, want)
	}
}

// savedRemote reads the persisted remote-route table from settings.json.
func savedRemote(t *testing.T) []RemoteConnection {
	t.Helper()
	cfg, err := LoadConfig("settings.json")
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	return cfg.AmsRouter.RemoteConnections
}

func TestRouterAddRouteViaDiscovery(t *testing.T) {
	deadDialSeam(t)
	r, _, port := startRouteRouter(t)

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	req := addRouteRequest(11, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultOK)

	// The live table carries the route.
	rc, ok := r.configuredRemote(remoteNetId)
	if !ok {
		t.Fatal("route not in the live table")
	}
	if rc.Name != "TestRoute" || rc.Address != "10.0.0.2" || rc.Type != "TCP_IP" {
		t.Errorf("live route = %+v, want TestRoute/10.0.0.2/TCP_IP", rc)
	}

	// The change is persisted, and the unknown Logging section survives.
	saved := savedRemote(t)
	if len(saved) != 1 {
		t.Fatalf("persisted routes = %d, want 1", len(saved))
	}
	if saved[0] != (RemoteConnection{Name: "TestRoute", Address: "10.0.0.2", NetId: "10.0.0.2.1.1", Type: "TCP_IP"}) {
		t.Errorf("persisted route = %+v", saved[0])
	}
	var raw map[string]json.RawMessage
	data, err := os.ReadFile("settings.json")
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if _, ok := raw["Logging"]; !ok {
		t.Error("persistence dropped the unknown Logging section")
	}

	// A duplicate NetId is refused.
	req = addRouteRequest(12, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultRouteExists)

	// A request without a usable NetId tag is refused.
	req = &discoMessage{
		InvokeID:  13,
		ServiceID: svcAddRoute,
		Tags:      []discoTag{{ID: tagIPAddress, Value: []byte{10, 0, 0, 2}}},
	}
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultInvalidRequest)

	// Without a RouteName the NetId string is the default name.
	other, err := ams.ParseNetId("10.0.0.3.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	req = addRouteRequest(14, other, []byte{10, 0, 0, 3}, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultOK)
	rc, ok = r.configuredRemote(other)
	if !ok || rc.Name != other.String() {
		t.Errorf("default-named route = (%+v, %v), want name %q", rc, ok, other.String())
	}
}

func TestRouterReadRoutesViaDiscovery(t *testing.T) {
	deadDialSeam(t)
	r, _, port := startRouteRouter(t)

	first, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	second, err := ams.ParseNetId("10.0.0.3.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	for _, tc := range []struct {
		invoke int32
		netid  ams.NetId
		ip     []byte
		name   string
	}{
		{21, first, []byte{10, 0, 0, 2}, "Alpha"},
		{22, second, []byte{10, 0, 0, 3}, "Beta"},
	} {
		req := addRouteRequest(tc.invoke, tc.netid, tc.ip, tc.name)
		mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultOK)
	}

	req := &discoMessage{InvokeID: 23, ServiceID: svcReadRoutes}
	resp := discoRoundTrip(t, port, req)
	mustResult(t, resp, req, svcReadRoutes, resultOK)

	netIDs := resp.allTags(tagNetID)
	if len(netIDs) != 2 {
		t.Fatalf("NetId tags = %d, want 2", len(netIDs))
	}
	gotFirst, ok := (&discoMessage{Tags: netIDs[0:1]}).netID()
	if !ok || gotFirst != first {
		t.Errorf("first NetId tag = (%v, %v), want %v", gotFirst, ok, first)
	}
	gotSecond, ok := (&discoMessage{Tags: netIDs[1:2]}).netID()
	if !ok || gotSecond != second {
		t.Errorf("second NetId tag = (%v, %v), want %v", gotSecond, ok, second)
	}

	ips := resp.allTags(tagIPAddress)
	if len(ips) != 2 {
		t.Fatalf("IPAddress tags = %d, want 2", len(ips))
	}
	if string(ips[0].Value) != string([]byte{10, 0, 0, 2}) || string(ips[1].Value) != string([]byte{10, 0, 0, 3}) {
		t.Errorf("IP addrs = %v, %v, want 10.0.0.2 and 10.0.0.3", ips[0].Value, ips[1].Value)
	}

	names := resp.allTags(tagRouteName)
	if len(names) != 2 {
		t.Fatalf("RouteName tags = %d, want 2", len(names))
	}
	if name, _ := (&discoMessage{Tags: names[0:1]}).stringTag(tagRouteName); name != "Alpha" {
		t.Errorf("first route name = %q, want Alpha", name)
	}
	if name, _ := (&discoMessage{Tags: names[1:2]}).stringTag(tagRouteName); name != "Beta" {
		t.Errorf("second route name = %q, want Beta", name)
	}

	// The listing reflects the live table, not just the file.
	if _, ok := r.configuredRemote(first); !ok {
		t.Error("route missing from the live table")
	}
}

func TestRouterDeleteRouteViaDiscovery(t *testing.T) {
	deadDialSeam(t)
	r, _, port := startRouteRouter(t)

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	unknownNetId, err := ams.ParseNetId("10.0.0.9.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	add := addRouteRequest(31, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, add), add, svcAddRoute, resultOK)

	// Delete by NetId.
	req := deleteRouteRequest(32, remoteNetId, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultOK)
	if _, ok := r.configuredRemote(remoteNetId); ok {
		t.Error("route still in the live table after delete")
	}
	if saved := savedRemote(t); len(saved) != 0 {
		t.Errorf("persisted routes after delete = %+v, want none", saved)
	}

	// Deleting an unknown route is refused.
	req = deleteRouteRequest(33, unknownNetId, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultRouteNotFound)

	// Delete by RouteName alone.
	add = addRouteRequest(34, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, add), add, svcAddRoute, resultOK)
	req = deleteRouteRequest(35, ams.NetId{}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultOK)
	if _, ok := r.configuredRemote(remoteNetId); ok {
		t.Error("route still in the live table after name delete")
	}

	// An unknown name is refused; a request without tags is invalid.
	req = deleteRouteRequest(36, ams.NetId{}, "NoSuchRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultRouteNotFound)
	req = deleteRouteRequest(37, ams.NetId{}, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultInvalidRequest)
}

func TestRouterDeleteRouteClosesLiveLink(t *testing.T) {
	// A listener standing in for the peer router: it accepts the dial and
	// holds the link open. The seam is patched before the router starts so
	// its restore cleanup runs after r.Stop (cleanups are LIFO) — restoring
	// while connect loops are alive would race the seam.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()

	orig := remoteRouterAddress
	remoteRouterAddress = func(rc RemoteConnection) string { return ln.Addr().String() }
	t.Cleanup(func() { remoteRouterAddress = orig })

	r, _, port := startRouteRouter(t)

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}

	add := addRouteRequest(41, remoteNetId, []byte{127, 0, 0, 1}, "LiveRoute")
	mustResult(t, discoRoundTrip(t, port, add), add, svcAddRoute, resultOK)

	// The connect loop dials the listener and adopts the link.
	deadline := time.Now().Add(3 * time.Second)
	for !r.remoteAlive(remoteNetId) {
		if time.Now().After(deadline) {
			t.Fatal("live route was not established after AddRoute")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var peerConn net.Conn
	select {
	case peerConn = <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("peer did not receive the dial")
	}
	t.Cleanup(func() { _ = peerConn.Close() })

	// DeleteRoute drops the route and closes the link.
	req := deleteRouteRequest(42, remoteNetId, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultOK)
	if r.remoteAlive(remoteNetId) {
		t.Error("route still live after delete")
	}
	if saved := savedRemote(t); len(saved) != 0 {
		t.Errorf("persisted routes after delete = %+v, want none", saved)
	}

	// The closed link must not be re-dialed: the connect loop ended.
	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := peerConn.Read(make([]byte, 1)); err == nil {
		t.Error("peer link still readable after delete, want closure")
	}
	select {
	case extra := <-accepted:
		t.Error("connect loop re-dialed a deleted route")
		_ = extra.Close()
	case <-time.After(500 * time.Millisecond):
	}
}

func TestRouterRoutePersistenceFailureRollsBack(t *testing.T) {
	deadDialSeam(t)
	r, _, port := startRouteRouter(t)

	remoteNetId, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	original, err := os.ReadFile("settings.json")
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}

	// Add without a config file: the route must roll back so the live
	// table and the file stay consistent.
	if err := os.Remove("settings.json"); err != nil {
		t.Fatalf("remove settings: %v", err)
	}
	req := addRouteRequest(51, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultInternal)
	if _, ok := r.configuredRemote(remoteNetId); ok {
		t.Error("route stayed in the live table after a failed persist")
	}

	// With the file back, the add succeeds and persists.
	if err := os.WriteFile("settings.json", original, 0o666); err != nil {
		t.Fatalf("restore settings: %v", err)
	}
	req = addRouteRequest(52, remoteNetId, []byte{10, 0, 0, 2}, "TestRoute")
	mustResult(t, discoRoundTrip(t, port, req), req, svcAddRoute, resultOK)
	if saved := savedRemote(t); len(saved) != 1 {
		t.Fatalf("persisted routes = %d, want 1", len(saved))
	}

	// Delete without a config file: the deletion rolls back — the route
	// returns to the live table, matching the (unchanged) pre-delete file.
	if err := os.Remove("settings.json"); err != nil {
		t.Fatalf("remove settings: %v", err)
	}
	req = deleteRouteRequest(53, remoteNetId, "")
	mustResult(t, discoRoundTrip(t, port, req), req, svcDeleteRoute, resultInternal)
	if _, ok := r.configuredRemote(remoteNetId); !ok {
		t.Error("route did not return to the live table after a failed delete-persist")
	}
}

func TestRouterDiscoveryMalformedRequest(t *testing.T) {
	_, netid, port := startDiscoveryRouter(t)

	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()
	dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}

	// A garbage datagram fails unmarshalling and must not kill the loop:
	// a ServerInfo request right after it still gets answered (loopback
	// UDP from one socket keeps the delivery order).
	if _, err := pc.WriteTo([]byte{0xDE, 0xAD, 0xBE, 0xEF}, dst); err != nil {
		t.Fatalf("write garbage: %v", err)
	}

	req := &discoMessage{InvokeID: 43, ServiceID: svcServerInfo}
	data, err := discoMarshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := pc.WriteTo(data, dst); err != nil {
		t.Fatalf("write request: %v", err)
	}

	_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read response after garbage: %v", err)
	}
	resp, err := discoUnmarshal(buf[:n])
	if err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.InvokeID != req.InvokeID || resp.Address.NetID != netid {
		t.Errorf("response = (invoke %d, %v), want (%d, %v)",
			resp.InvokeID, resp.Address.NetID, req.InvokeID, netid)
	}
}

func TestRouterDiscoveryBindFailureKeepsRouterUp(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	// Occupy a UDP port before the router tries to bind it.
	blocker, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer blocker.Close()
	port := blocker.LocalAddr().(*net.UDPAddr).Port

	netid, err := ams.ParseNetId("192.168.1.20.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	r := NewRouter()
	cfg := &Config{}
	cfg.AmsRouter.Name = "TestRouter"
	cfg.AmsRouter.NetId = netid.String()
	cfg.AmsRouter.TcpPort = freePort(t)
	cfg.AmsRouter.UdpDiscoveryPort = port
	// Discovery is auxiliary: the router must start without it.
	if err := r.start(cfg); err != nil {
		t.Fatalf("start with occupied discovery port: %v", err)
	}
	t.Cleanup(r.Stop)
}

// TestRemoteAddressIP covers the configured-address parser: bare IPs, IP
// host:port pairs, hostnames and malformed strings.
func TestRemoteAddressIP(t *testing.T) {
	tests := []struct {
		address string
		want    string // "" means nil
	}{
		{"192.168.1.21", "192.168.1.21"},
		{"127.0.0.1:48898", "127.0.0.1"},
		{"10.0.0.1", "10.0.0.1"},
		{"router.example.com", ""},
		{"router.example.com:48898", ""},
		{"", ""},
		{"not an address", ""},
	}
	for _, tc := range tests {
		got := remoteAddressIP(tc.address)
		if tc.want == "" {
			if got != nil {
				t.Errorf("remoteAddressIP(%q) = %v, want nil", tc.address, got)
			}
			continue
		}
		if got == nil || got.String() != tc.want {
			t.Errorf("remoteAddressIP(%q) = %v, want %s", tc.address, got, tc.want)
		}
	}
}

// TestRouteResultCode maps the internal route errors onto the discovery
// result codes; unknown errors fall back to resultInternal.
func TestRouteResultCode(t *testing.T) {
	tests := []struct {
		err  error
		want int32
	}{{errRouteExists, resultRouteExists}, {errRouteNotFound, resultRouteNotFound},
		{errRouterStopping, resultRouterStopping},
		{errors.New("boom"), resultInternal}}
	for _, tc := range tests {
		if got := routeResultCode(tc.err); got != tc.want {
			t.Errorf("routeResultCode(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}
