package router

import (
	"net"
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

// TestRouterDiscoveryIgnoresRouteServices checks that the route-management
// services stay unanswered: this router's routes come from its
// configuration, not from discovery — the official managed router likewise
// carries no UDP route-service handler (see interop route-service test).
func TestRouterDiscoveryIgnoresRouteServices(t *testing.T) {
	_, _, port := startDiscoveryRouter(t)

	netID, err := ams.ParseNetId("192.168.1.50.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	cases := []struct {
		name string
		req  *discoMessage
	}{
		{
			"AddRoute",
			&discoMessage{
				InvokeID:  7,
				ServiceID: svcAddRoute,
				Tags: []discoTag{
					discoNetIDTag(netID),
					{ID: tagIPAddress, Value: []byte{192, 168, 1, 50}},
					discoStringTag(tagRouteName, "TestRoute"),
				},
			},
		},
		{
			"ReadRoutes",
			&discoMessage{InvokeID: 8, ServiceID: svcReadRoutes},
		},
		{
			"DeleteRoute",
			&discoMessage{
				InvokeID:  9,
				ServiceID: svcDeleteRoute,
				Tags:      []discoTag{discoStringTag(tagRouteName, "TestRoute")},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := discoMarshal(tc.req)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			defer pc.Close()
			if _, err := pc.WriteTo(data, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}); err != nil {
				t.Fatalf("write: %v", err)
			}

			_ = pc.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			buf := make([]byte, 4096)
			if n, _, err := pc.ReadFrom(buf); err == nil {
				t.Errorf("%s answered with %d bytes, want silence", tc.name, n)
			}
		})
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
