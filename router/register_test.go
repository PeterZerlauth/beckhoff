package router

import (
	"encoding/binary"
	"io"
	"net"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// TestHandleRegisterOfficialResponse verifies the router side of the official
// PortConnect handshake. When a peer (e.g. an official Beckhoff client) sends
// [cmd=0x1000][len=2][port], the router must answer with
// [cmd=0x1000][len=8][netid (6)][port (LE16)] and register a route. The
// length field matters: official clients frame packets as len+6 bytes.
func TestHandleRegisterOfficialResponse(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	clientConn, routerConn := net.Pipe()
	defer clientConn.Close()

	c := NewClient(routerConn, r)

	done := make(chan struct{})
	go func() {
		defer close(done)

		// Official client requests AMS port 4097.
		var req [8]byte
		binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdPortConnect)
		binary.LittleEndian.PutUint32(req[2:6], 2)
		binary.LittleEndian.PutUint16(req[6:8], 4097)
		if _, err := clientConn.Write(req[:]); err != nil {
			t.Errorf("write PortConnect: %v", err)
			return
		}

		var res [14]byte
		if _, err := io.ReadFull(clientConn, res[:]); err != nil {
			t.Errorf("read response: %v", err)
			return
		}
		if got := binary.LittleEndian.Uint16(res[0:2]); got != ams.AmsTcpCmdPortConnect {
			t.Errorf("command = 0x%04X, want 0x1000", got)
		}
		if got := binary.LittleEndian.Uint32(res[2:6]); got != 8 {
			t.Errorf("length = %d, want 8 (netid+port)", got)
		}
		if got := ams.NetId(res[6:12]); got != r.localNetId {
			t.Errorf("netid = %v, want %v", got, r.localNetId)
		}
		if got := binary.LittleEndian.Uint16(res[12:14]); got != 4097 {
			t.Errorf("port = %d, want 4097", got)
		}
	}()

	if err := c.handleRegister(); err != nil {
		t.Fatalf("handleRegister: %v", err)
	}
	<-done

	// The route must be registered under the router NetId + requested port.
	r.mu.RLock()
	_, ok := r.routes[routeKey{netId: r.localNetId, port: 4097}]
	r.mu.RUnlock()
	if !ok {
		t.Error("route for localNetId:4097 not registered")
	}
}

// TestHandleRegisterAutoAssignPort verifies that a peer registering with
// UNFIXEDPORT (0) is handed a free port from the dynamic client range,
// skipping ports that are already taken — the official TwinCAT router
// behaviour.
func TestHandleRegisterAutoAssignPort(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	// Occupy the first dynamic port; the next registration must skip it.
	if _, err := r.Register(r.localNetId, ams.AmsPortClientFirst, NewClient(nil, r)); err != nil {
		t.Fatalf("pre-register: %v", err)
	}

	clientConn, routerConn := net.Pipe()
	defer clientConn.Close()

	c := NewClient(routerConn, r)

	done := make(chan struct{})
	go func() {
		defer close(done)

		// Official client asks for a router-assigned port.
		var req [8]byte
		binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdPortConnect)
		binary.LittleEndian.PutUint32(req[2:6], 2)
		binary.LittleEndian.PutUint16(req[6:8], ams.AmsPortUnfixed)
		if _, err := clientConn.Write(req[:]); err != nil {
			t.Errorf("write PortConnect: %v", err)
			return
		}

		var res [14]byte
		if _, err := io.ReadFull(clientConn, res[:]); err != nil {
			t.Errorf("read response: %v", err)
			return
		}
		if got := binary.LittleEndian.Uint16(res[12:14]); got != ams.AmsPortClientFirst+1 {
			t.Errorf("assigned port = %d, want %d (first free after the taken one)",
				got, ams.AmsPortClientFirst+1)
		}
	}()

	if err := c.handleRegister(); err != nil {
		t.Fatalf("handleRegister: %v", err)
	}
	<-done

	// The assigned route must be registered under the router NetId.
	r.mu.RLock()
	_, ok := r.routes[routeKey{netId: r.localNetId, port: ams.AmsPortClientFirst + 1}]
	r.mu.RUnlock()
	if !ok {
		t.Errorf("route for localNetId:%d not registered", ams.AmsPortClientFirst+1)
	}
}

// TestHandleRegisterGetLocalIdRequest verifies that the router answers the
// official client's GetLocalId request (AMS/TCP 0x1002) — sent before
// PortConnect — with [cmd=0x1002][len=6][netid (6)], and then continues the
// PortConnect handshake on the same connection. The official client accepts
// the request reply only when the declared length is 6.
func TestHandleRegisterGetLocalIdRequest(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	clientConn, routerConn := net.Pipe()
	defer clientConn.Close()

	c := NewClient(routerConn, r)

	done := make(chan struct{})
	go func() {
		defer close(done)

		// The official client queries the router's NetId first:
		// [cmd=0x1002][len=4][4 reserved bytes].
		var req [10]byte
		binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdGetLocalId)
		binary.LittleEndian.PutUint32(req[2:6], 4)
		if _, err := clientConn.Write(req[:]); err != nil {
			t.Errorf("write request: %v", err)
			return
		}

		// The reply must be [cmd=0x1002][len=6][netid (6)].
		var idRes [12]byte
		if _, err := io.ReadFull(clientConn, idRes[:]); err != nil {
			t.Errorf("read request response: %v", err)
			return
		}
		if got := binary.LittleEndian.Uint16(idRes[0:2]); got != ams.AmsTcpCmdGetLocalId {
			t.Errorf("request command = 0x%04X, want 0x1002", got)
		}
		if got := binary.LittleEndian.Uint32(idRes[2:6]); got != 6 {
			t.Errorf("request length = %d, want 6 (netid)", got)
		}
		if got := ams.NetId(idRes[6:12]); got != r.localNetId {
			t.Errorf("request netid = %v, want %v", got, r.localNetId)
		}

		// Registration then continues on the same connection.
		var req [8]byte
		binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdPortConnect)
		binary.LittleEndian.PutUint32(req[2:6], 2)
		binary.LittleEndian.PutUint16(req[6:8], 4098)
		if _, err := clientConn.Write(req[:]); err != nil {
			t.Errorf("write PortConnect: %v", err)
			return
		}

		var res [14]byte
		if _, err := io.ReadFull(clientConn, res[:]); err != nil {
			t.Errorf("read PortConnect response: %v", err)
			return
		}
		if got := binary.LittleEndian.Uint16(res[0:2]); got != ams.AmsTcpCmdPortConnect {
			t.Errorf("command = 0x%04X, want 0x1000", got)
		}
		if got := binary.LittleEndian.Uint16(res[12:14]); got != 4098 {
			t.Errorf("port = %d, want 4098", got)
		}
	}()

	if err := c.handleRegister(); err != nil {
		t.Fatalf("handleRegister: %v", err)
	}
	<-done

	r.mu.RLock()
	_, ok := r.routes[routeKey{netId: r.localNetId, port: 4098}]
	r.mu.RUnlock()
	if !ok {
		t.Error("route for localNetId:4098 not registered")
	}
}

// TestHandleRegisterRequestOnlyConnection verifies the request-on-dedicated-socket
// variant: the official client can discover the NetId on its own socket and
// close it after reading the reply. The router answers the request and then
// shuts the connection down cleanly (EOF), registering no route.
func TestHandleRegisterRequestOnlyConnection(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	clientConn, routerConn := net.Pipe()
	defer clientConn.Close()

	c := NewClient(routerConn, r)

	done := make(chan struct{})
	go func() {
		defer close(done)

		var req [10]byte
		binary.LittleEndian.PutUint16(req[0:2], ams.AmsTcpCmdGetLocalId)
		binary.LittleEndian.PutUint32(req[2:6], 4)
		if _, err := clientConn.Write(req[:]); err != nil {
			t.Errorf("write request: %v", err)
			return
		}

		var idRes [12]byte
		if _, err := io.ReadFull(clientConn, idRes[:]); err != nil {
			t.Errorf("read request response: %v", err)
			return
		}
		if got := binary.LittleEndian.Uint32(idRes[2:6]); got != 6 {
			t.Errorf("request length = %d, want 6", got)
		}

		// The official client closes the discovery socket after reading
		// the NetId.
		if err := clientConn.Close(); err != nil {
			t.Errorf("close request connection: %v", err)
		}
	}()

	if err := c.handleRegister(); err != io.EOF {
		t.Fatalf("handleRegister = %v, want EOF after a request-only peer", err)
	}
	<-done

	r.mu.RLock()
	n := len(r.routes)
	r.mu.RUnlock()
	if n != 0 {
		t.Errorf("routes registered = %d, want 0", n)
	}
}
