package client

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// TestRegisterOfficialPortConnect verifies the client speaks the official
// AMS/TCP PortConnect handshake byte-for-byte. It must request a dynamic port
// with [cmd=0x1000][len=2][port=0 (UNFIXEDPORT) (LE16)] and adopt the
// NetId/port carried in the router's [cmd=0x1000][len=8][netid (6)][port
// (LE16)] reply — exactly the layout used by the official Beckhoff TcpRouter.
func TestRegisterOfficialPortConnect(t *testing.T) {
	clientConn, routerConn := net.Pipe()
	defer routerConn.Close()

	c := NewClient()
	c.timeout = 2 * time.Second

	errCh := make(chan error, 1)
	go func() { errCh <- c.register(clientConn) }()

	var req [8]byte
	if _, err := io.ReadFull(routerConn, req[:]); err != nil {
		t.Fatalf("read PortConnect request: %v", err)
	}
	if got := binary.LittleEndian.Uint16(req[0:2]); got != ams.AmsTcpCmdPortConnect {
		t.Errorf("command = 0x%04X, want 0x1000 (PortConnect)", got)
	}
	if got := binary.LittleEndian.Uint32(req[2:6]); got != 2 {
		t.Errorf("length = %d, want 2", got)
	}
	if got := binary.LittleEndian.Uint16(req[6:8]); got != ams.AmsPortUnfixed {
		t.Errorf("requested port = %d, want %d (UNFIXEDPORT)", got, ams.AmsPortUnfixed)
	}

	// Reply the way an official router would: assign a dynamic port.
	wantNetId := ams.NetId{10, 0, 0, 9, 1, 1}
	const wantPort = 40000
	var res [14]byte
	binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdPortConnect)
	binary.LittleEndian.PutUint32(res[2:6], 8) // netid (6) + port (2)
	copy(res[6:12], wantNetId[:])
	binary.LittleEndian.PutUint16(res[12:14], wantPort)
	if _, err := routerConn.Write(res[:]); err != nil {
		t.Fatalf("write PortConnect response: %v", err)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("register: %v", err)
	}
	if c.localNetId != wantNetId {
		t.Errorf("localNetId = %v, want router-assigned %v", c.localNetId, wantNetId)
	}
	if c.localPort != wantPort {
		t.Errorf("localPort = %d, want router-assigned %d", c.localPort, wantPort)
	}
}

// TestSendPortCloseOfficial verifies Close() releases the AMS port with the
// official PortClose command: [cmd=0x0001][len=2][port (LE16)].
func TestSendPortCloseOfficial(t *testing.T) {
	clientConn, routerConn := net.Pipe()
	defer routerConn.Close()

	c := NewClient()
	c.timeout = 2 * time.Second
	c.localPort = 40000 // port previously assigned by the router

	go c.sendPortClose(clientConn)

	var req [8]byte
	if _, err := io.ReadFull(routerConn, req[:]); err != nil {
		t.Fatalf("read PortClose: %v", err)
	}
	if got := binary.LittleEndian.Uint16(req[0:2]); got != ams.AmsTcpCmdPortClose {
		t.Errorf("command = 0x%04X, want 0x0001 (PortClose)", got)
	}
	if got := binary.LittleEndian.Uint32(req[2:6]); got != 2 {
		t.Errorf("length = %d, want 2", got)
	}
	if got := binary.LittleEndian.Uint16(req[6:8]); got != 40000 {
		t.Errorf("port = %d, want 40000", got)
	}
}
