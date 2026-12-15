package router

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

func TestReadPacketErrorPaths(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	t.Run("EOF", func(t *testing.T) {
		conn, peer := net.Pipe()
		c := NewClient(conn, NewRouter())
		peer.Close() // the reader now sees EOF
		if _, _, err := c.readPacket(); err == nil {
			t.Error("readPacket on closed connection should fail")
		}
	})

	t.Run("TooLarge", func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		c := NewClient(conn, NewRouter())

		var hdr [ams.TcpHeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[0:2], ams.AmsTcpCmdPacket)
		binary.LittleEndian.PutUint32(hdr[2:6], ams.MaxPacketSize+1)
		go peer.Write(hdr[:])

		if _, _, err := c.readPacket(); err == nil {
			t.Error("readPacket with oversized length should fail")
		}
	})

	t.Run("TruncatedBody", func(t *testing.T) {
		conn, peer := net.Pipe()
		c := NewClient(conn, NewRouter())

		go func() {
			var hdr [ams.TcpHeaderSize]byte
			binary.LittleEndian.PutUint16(hdr[0:2], ams.AmsTcpCmdPacket)
			binary.LittleEndian.PutUint32(hdr[2:6], 100) // claim 100 bytes...
			peer.Write(hdr[:])
			peer.Write(make([]byte, 4)) // ...but only send 4, then hang up
			peer.Close()
		}()

		if _, _, err := c.readPacket(); err == nil {
			t.Error("readPacket with truncated body should fail")
		}
	})
}

func TestHandleRegisterErrorPaths(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	newRouterWithNetId := func() *Router {
		r := NewRouter()
		r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}
		return r
	}

	t.Run("WrongFirstCommand", func(t *testing.T) {
		r := newRouterWithNetId()
		conn, peer := net.Pipe()
		defer peer.Close()
		c := NewClient(conn, r)

		go func() {
			frame := binary.LittleEndian.AppendUint16(nil, 0x9999) // not PortConnect
			frame = binary.LittleEndian.AppendUint32(frame, 2)
			frame = binary.LittleEndian.AppendUint16(frame, 851)
			peer.Write(frame)
		}()

		_, err := c.handleRegister()
		if err == nil {
			t.Fatal("handleRegister with wrong command should fail")
		}
	})

	t.Run("ShortBody", func(t *testing.T) {
		r := newRouterWithNetId()
		conn, peer := net.Pipe()
		defer peer.Close()
		c := NewClient(conn, r)

		go func() {
			frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPortConnect)
			frame = binary.LittleEndian.AppendUint32(frame, 1) // length 1 < 2
			frame = append(frame, 0)
			peer.Write(frame)
		}()

		_, err := c.handleRegister()
		if err == nil {
			t.Fatal("handleRegister with short body should fail")
		}
	})

	t.Run("RegisterFails", func(t *testing.T) {
		r := newRouterWithNetId()
		// Exhaust the dynamic port range so an unfixed registration fails.
		r.mu.Lock()
		for p := ams.AmsPortClientFirst; p <= ams.AmsPortClientLast; p++ {
			r.routes[routeKey{netId: r.localNetId, port: p}] = nil
		}
		r.mu.Unlock()

		conn, peer := net.Pipe()
		defer peer.Close()
		c := NewClient(conn, r)

		go func() {
			frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPortConnect)
			frame = binary.LittleEndian.AppendUint32(frame, 2)
			frame = binary.LittleEndian.AppendUint16(frame, ams.AmsPortUnfixed)
			peer.Write(frame)
		}()

		_, err := c.handleRegister()
		if err == nil {
			t.Fatal("handleRegister with exhausted ports should fail")
		}
	})

	t.Run("WriteResponseFails", func(t *testing.T) {
		r := newRouterWithNetId()
		conn, peer := net.Pipe()
		c := NewClient(conn, r)

		go func() {
			frame := binary.LittleEndian.AppendUint16(nil, ams.AmsTcpCmdPortConnect)
			frame = binary.LittleEndian.AppendUint32(frame, 2)
			frame = binary.LittleEndian.AppendUint16(frame, 851)
			peer.Write(frame)
			// Hang up before the router can write the response.
			peer.Close()
		}()

		if _, err := c.handleRegister(); err == nil {
			t.Fatal("handleRegister should fail when the response write fails")
		}
	})
}

func TestRunRegisterFailure(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	conn, peer := net.Pipe()
	r := NewRouter()
	c := NewClient(conn, r)

	done := make(chan struct{})
	go func() {
		c.Run() // handleRegister fails on EOF -> Run returns
		close(done)
	}()

	_ = peer.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after failed registration")
	}
}

func TestHandleRegisterWriteLocalIdFailure(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)

	conn, peer := net.Pipe()
	defer conn.Close()
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}
	c := NewClient(conn, r)

	// The peer asks for the router's NetId and disappears, so answering the
	// request fails and handleRegister surfaces the error.
	go func() {
		var hdr [ams.TcpHeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[0:2], ams.AmsTcpCmdGetLocalId)
		binary.LittleEndian.PutUint32(hdr[2:6], 0)
		peer.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_, _ = peer.Write(hdr[:])
		peer.Close()
	}()

	if _, err := c.handleRegister(); err == nil {
		t.Error("handleRegister err = nil, want write failure answering GetLocalId")
	}
}
