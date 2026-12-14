package client

import (
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// This file verifies improvement-list item A3 (connection reuse): after a
// single Connect, every request mode must reuse the one registered router
// connection — no operation may dial a new TCP connection. The audit found
// the guarantee structural (the package has a single net.DialTimeout in
// ConnectAddress and every request funnels through do(), which writes to
// c.conn); the test below pins it empirically so a future per-op dial cannot
// slip in unnoticed.

// countingListener wraps a net.Listener and counts accepted TCP connections.
type countingListener struct {
	net.Listener
	accepts atomic.Int64
}

func (l *countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return conn, err
}

// startReuseResponder runs a minimal AMS/TCP endpoint on the listener: it
// completes the PortConnect registration handshake and then answers
// read/write/readWrite and notification requests with valid responses, so
// every client request mode completes normally. It only ever answers on a
// connection the client opened — it never dials.
func startReuseResponder(t *testing.T, ln *countingListener) {
	t.Helper()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // listener closed at test teardown
			}
			go serveReuseConn(conn)
		}
	}()
}

// serveReuseConn handles one client connection: the registration handshake,
// then a request/response loop. Any read or write error ends the connection
// (including the client's Close at test teardown).
func serveReuseConn(conn net.Conn) {
	// PortConnect handshake: the client sends [cmd=0x1000][len=2][port];
	// reply with an assigned NetId+port so Connect can finish.
	var req [8]byte
	if _, err := io.ReadFull(conn, req[:]); err != nil {
		_ = conn.Close()
		return
	}
	if binary.LittleEndian.Uint16(req[0:2]) != ams.AmsTcpCmdPortConnect {
		_ = conn.Close()
		return
	}
	var res [14]byte
	binary.LittleEndian.PutUint16(res[0:2], ams.AmsTcpCmdPortConnect)
	binary.LittleEndian.PutUint32(res[2:6], 8)
	copy(res[6:12], []byte{127, 0, 0, 1, 1, 1})
	binary.LittleEndian.PutUint16(res[12:14], 32768) // router-assigned AMS port
	if _, err := conn.Write(res[:]); err != nil {
		_ = conn.Close()
		return
	}

	// Request/response loop.
	for {
		var tcp [ams.TcpHeaderSize]byte
		if _, err := io.ReadFull(conn, tcp[:]); err != nil {
			return
		}
		length := binary.LittleEndian.Uint32(tcp[2:6])
		if length > ams.MaxPacketSize || length < ams.HeaderSize {
			return
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		hdr, err := ams.Decode(body[:ams.HeaderSize])
		if err != nil {
			continue // undecodable frame: ignore, keep reading
		}
		respHdr, respBody, ok := reuseRespond(hdr, body[ams.HeaderSize:])
		if !ok {
			continue
		}
		frame := make([]byte, 0, ams.TcpHeaderSize+ams.HeaderSize+len(respBody))
		frame = binary.LittleEndian.AppendUint16(frame, ams.AmsTcpCmdPacket)
		frame = binary.LittleEndian.AppendUint32(frame, uint32(ams.HeaderSize+len(respBody)))
		frame = append(frame, respHdr.Encode()...)
		frame = append(frame, respBody...)
		if _, err := conn.Write(frame); err != nil {
			return
		}
	}
}

// reuseRespond builds a valid response for one request. It returns ok=false
// for commands with no response here (they are ignored).
func reuseRespond(req *ams.Header, payload []byte) (hdr *ams.Header, body []byte, ok bool) {
	switch req.CommandID {
	case ads.CmdRead:
		readLen := int(binary.LittleEndian.Uint32(payload[8:12]))
		data := make([]byte, readLen)
		for i := range data {
			data[i] = 0x2A
		}
		return respHeader(ads.CmdRead, req.InvokeID, 0, len(data)+8), readBody(0, data), true

	case ads.CmdWrite:
		return respHeader(ads.CmdWrite, req.InvokeID, 0, 4), writeBody(0), true

	case ads.CmdReadWrite:
		switch binary.LittleEndian.Uint32(payload[0:4]) {
		case ads.IgrpSymHandleByName:
			return respHeader(ads.CmdReadWrite, req.InvokeID, 0, 12), readBody(0, le32(0x1234)), true
		case ads.IgrpSymInfoByNameEx:
			entry := symbolEntry("REUSE.sym", "INT", "", 1, 2, 2, ads.DtInt16, 0)
			return respHeader(ads.CmdReadWrite, req.InvokeID, 0, len(entry)+8), readBody(0, entry), true
		default:
			readLen := int(binary.LittleEndian.Uint32(payload[8:12]))
			data := make([]byte, readLen)
			return respHeader(ads.CmdReadWrite, req.InvokeID, 0, len(data)+8), readBody(0, data), true
		}

	case ads.CmdAddNotification:
		// The notification response is [result(4)][handle(4)] with no length
		// field, so the body is assembled by hand — readBody would place a
		// length where the handle belongs.
		body := make([]byte, 8)
		binary.LittleEndian.PutUint32(body[4:8], 0x5678) // notification handle
		return respHeader(ads.CmdAddNotification, req.InvokeID, 0, 8), body, true

	case ads.CmdDeleteNotification:
		return respHeader(ads.CmdDeleteNotification, req.InvokeID, 0, 4), writeBody(0), true
	}
	return nil, nil, false
}

// TestConnectionReuseAcrossRequestModes verifies that a single Connect yields
// a single TCP connection that every request mode reuses. A counting listener
// records accepted TCP connections; a steady read/write workload plus the
// handle-based symbol flow and a notification add/delete must keep it at 1.
func TestConnectionReuseAcrossRequestModes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	cl := &countingListener{Listener: ln}
	startReuseResponder(t, cl)
	t.Cleanup(func() { _ = ln.Close() })

	c := NewClient()
	c.SetTimeout(3 * time.Second)
	c.SetRouterAddress(ln.Addr().String())
	if err := c.Connect("127.0.0.1.1.1", 851); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	if got := cl.accepts.Load(); got != 1 {
		t.Fatalf("accepts after Connect = %d, want 1", got)
	}

	// Steady read/write workload — the A3 target.
	const iterations = 50
	buf4 := make([]byte, 4)
	buf2 := make([]byte, 2)
	wdata := le32(7)
	for i := 0; i < iterations; i++ {
		if err := c.Read(1, 2, buf4); err != nil {
			t.Fatalf("iter %d read: %v", i, err)
		}
		if err := c.Write(1, 5, wdata); err != nil {
			t.Fatalf("iter %d write: %v", i, err)
		}
		if err := c.ReadWrite(1, 3, buf2, le32(21)); err != nil {
			t.Fatalf("iter %d readwrite: %v", i, err)
		}
	}

	// Handle-based symbol flow: NewSymbol resolves the name and caches the
	// value handle; Read/Write then go through ADSIGRP_SYM_VALBYHND.
	sym, err := c.NewSymbol("REUSE.sym")
	if err != nil {
		t.Fatalf("NewSymbol: %v", err)
	}
	if err := sym.Read(buf2); err != nil {
		t.Fatalf("symbol read: %v", err)
	}
	if err := sym.Write(wdata); err != nil {
		t.Fatalf("symbol write: %v", err)
	}
	if err := sym.Release(); err != nil {
		t.Fatalf("symbol release: %v", err)
	}

	// Notification add/delete — a path A3 flagged for per-op dialing.
	h, err := c.AddDeviceNotification(1, 2, 4, ads.AdsTransServerOnCha, time.Millisecond, 0,
		func(n DeviceNotification) {})
	if err != nil {
		t.Fatalf("AddDeviceNotification: %v", err)
	}
	if err := c.DeleteDeviceNotification(h); err != nil {
		t.Fatalf("DeleteDeviceNotification: %v", err)
	}

	// The workload must not have opened any additional TCP connection.
	if got := cl.accepts.Load(); got != 1 {
		t.Errorf("accepts after workload = %d, want 1 (connection churn detected)", got)
	}
	if !c.IsConnected() {
		t.Error("client is not connected after the workload")
	}
}
