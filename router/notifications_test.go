package router

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

/* ===================== FRAME HELPERS ===================== */

func le32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

// le32s concatenates the little-endian uint32 encodings of all values.
func le32s(vals ...uint32) []byte {
	out := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint32(out[4*i:], v)
	}
	return out
}

// notifBody assembles an AMS header (target/source/cmd/state) plus payload —
// the exact input trackNotifFrame sees after the 6-byte AMS/TCP header.
func notifBody(targetNetId ams.NetId, targetPort uint16, srcNetId ams.NetId, srcPort uint16, cmd, stateFlags uint16, payload []byte) []byte {
	body := make([]byte, ams.HeaderSize+len(payload))
	var hdr ams.Header
	hdr.TargetNetId = targetNetId
	hdr.TargetPort = targetPort
	hdr.SourceNetId = srcNetId
	hdr.SourcePort = srcPort
	hdr.CommandID = cmd
	hdr.StateFlags = stateFlags
	hdr.DataLength = uint32(len(payload))
	hdr.EncodeTo(body)
	copy(body[ams.HeaderSize:], payload)
	return body
}

// buildAmsTcpFrame assembles a full wire frame: 6-byte AMS/TCP header, AMS
// header, then payload.
func buildAmsTcpFrame(src, dst ams.Address, cmd, stateFlags uint16, payload []byte) []byte {
	frame := make([]byte, ams.TcpHeaderSize+ams.HeaderSize+len(payload))
	binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(frame[2:6], uint32(ams.HeaderSize+len(payload)))

	var hdr ams.Header
	hdr.TargetNetId = dst.NetId
	hdr.TargetPort = dst.Port
	hdr.SourceNetId = src.NetId
	hdr.SourcePort = src.Port
	hdr.CommandID = cmd
	hdr.StateFlags = stateFlags
	hdr.DataLength = uint32(len(payload))
	hdr.EncodeTo(frame[ams.TcpHeaderSize:])
	copy(frame[ams.TcpHeaderSize+ams.HeaderSize:], payload)
	return frame
}

// readAMSTcpFrame reads one full wire frame with a deadline.
func readAMSTcpFrame(conn net.Conn, timeout time.Duration) ([]byte, error) {
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var tcp [ams.TcpHeaderSize]byte
	if _, err := io.ReadFull(conn, tcp[:]); err != nil {
		return nil, err
	}
	length := binary.LittleEndian.Uint32(tcp[2:6])
	if length > ams.MaxPacketSize {
		return nil, io.ErrUnexpectedEOF
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, err
	}
	frame := make([]byte, ams.TcpHeaderSize+int(length))
	copy(frame, tcp[:])
	copy(frame[ams.TcpHeaderSize:], body)
	return frame, nil
}

// ===================== TRACKING =====================

// TestNotificationTrackRecordAndRemove verifies that a successful
// AddDeviceNotification response records the handle on the subscribing client
// and that a DeleteDeviceNotification request from that client forgets it
// (router_specs.md §4.4).
func TestNotificationTrackRecordAndRemove(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}

	clientNetId := r.localNetId
	clientPort := uint16(ams.AmsPortClientFirst)
	client := NewClient(nil, r)
	client.netId = clientNetId
	client.port = clientPort
	if _, err := r.Register(clientNetId, clientPort, client); err != nil {
		t.Fatalf("register client: %v", err)
	}

	serverNetId := ams.NetId{192, 168, 1, 20, 2, 1}
	serverPort := uint16(25000)
	const handle = uint32(42)

	// A successful AddNotification response, addressed to the client.
	resp := notifBody(clientNetId, clientPort, serverNetId, serverPort,
		ads.CmdAddNotification, ams.AmsStateResponse,
		append(le32(0), le32(handle)...)) // [result=0][handle]
	r.trackNotifFrame(client, resp)

	notifs := client.snapshotClientNotifs()
	if len(notifs) != 1 || notifs[0].handle != handle ||
		notifs[0].netId != serverNetId || notifs[0].port != serverPort {
		t.Fatalf("after add response: notifs = %+v, want one record for handle %d at %v:%d",
			notifs, handle, serverNetId, serverPort)
	}

	// A failed response (non-zero result) must not record anything.
	failResp := notifBody(clientNetId, clientPort, serverNetId, serverPort,
		ads.CmdAddNotification, ams.AmsStateResponse,
		append(le32(uint32(ads.DeviceInvalidWatchsize)), le32(0)...))
	r.trackNotifFrame(client, failResp)
	if got := client.snapshotClientNotifs(); len(got) != 1 {
		t.Errorf("failed add response changed the table: %d records, want 1", len(got))
	}

	// The client deletes the registration: the request must drop the record.
	delReq := notifBody(serverNetId, serverPort, clientNetId, clientPort,
		ads.CmdDeleteNotification, ams.AmsStateRequest, le32(handle))
	r.trackNotifFrame(client, delReq)
	if got := client.snapshotClientNotifs(); len(got) != 0 {
		t.Errorf("after delete request: notifs = %+v, want empty", got)
	}
}

// TestNotificationTrackIgnoresUnrelated verifies the tracking hook is a no-op
// for commands and frame shapes it does not care about, so the forwarding hot
// path is unaffected.
func TestNotificationTrackIgnoresUnrelated(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	client := NewClient(nil, r)

	// Short frame, a plain read request, and a notification response with a
	// truncated payload must all be ignored without panic.
	r.trackNotifFrame(client, []byte{1, 2, 3})
	r.trackNotifFrame(client, notifBody(ams.NetId{}, 0, ams.NetId{}, 0,
		ads.CmdRead, ams.AmsStateRequest, le32(0)))
	r.trackNotifFrame(client, notifBody(ams.NetId{}, 0, ams.NetId{}, 0,
		ads.CmdAddNotification, ams.AmsStateResponse, le32(0))) // missing handle
	if got := client.snapshotClientNotifs(); len(got) != 0 {
		t.Errorf("unrelated frames recorded notifications: %d", len(got))
	}
}

/* ===================== CLEANUP ===================== */

// TestNotificationCleanupSendsDeleteAndReservesPort verifies that disconnect
// cleanup sends a DeleteDeviceNotification to the server for each held handle
// and reserves the client's port (router_specs.md §4.4).
func TestNotificationCleanupSendsDeleteAndReservesPort(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	r.localNetId = localNetId

	// Server route on a pipe so the cleanup delete can be observed.
	serverPort := uint16(25000)
	srvConn, srvPeer := net.Pipe()
	defer srvPeer.Close()
	srvClient := NewClient(srvConn, r)
	if _, err := r.Register(localNetId, serverPort, srvClient); err != nil {
		t.Fatalf("register server: %v", err)
	}

	// A disconnected client that still holds a notification handle.
	clientPort := uint16(ams.AmsPortClientFirst)
	client := NewClient(nil, r)
	client.netId = localNetId
	client.port = clientPort
	const handle = uint32(7)
	client.addClientNotif(clientNotif{handle: handle, netId: localNetId, port: serverPort})

	// Cleanup blocks on the pipe write until the delete is read, so run it
	// alongside the read.
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.cleanupClientNotifications(client)
	}()

	frame, err := readAMSTcpFrame(srvPeer, 2*time.Second)
	if err != nil {
		t.Fatalf("read cleanup delete: %v", err)
	}
	<-done

	// The frame must be a DeleteDeviceNotification for the handle, addressed
	// to the server with the client as source.
	body := frame[ams.TcpHeaderSize:]
	if len(body) < ams.HeaderSize+4 {
		t.Fatalf("cleanup frame too short: %d bytes", len(body))
	}
	var hdr ams.Header
	if err := ams.DecodeInto(body, &hdr); err != nil {
		t.Fatalf("decode cleanup header: %v", err)
	}
	if hdr.CommandID != ads.CmdDeleteNotification {
		t.Errorf("command = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdDeleteNotification)
	}
	if hdr.StateFlags != ams.AmsStateRequest {
		t.Errorf("state flags = 0x%04X, want request", hdr.StateFlags)
	}
	if hdr.TargetNetId != localNetId || hdr.TargetPort != serverPort {
		t.Errorf("target = %v:%d, want %v:%d", hdr.TargetNetId, hdr.TargetPort, localNetId, serverPort)
	}
	if hdr.SourceNetId != localNetId || hdr.SourcePort != clientPort {
		t.Errorf("source = %v:%d, want %v:%d", hdr.SourceNetId, hdr.SourcePort, localNetId, clientPort)
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize:]); got != handle {
		t.Errorf("deleted handle = %d, want %d", got, handle)
	}

	// The client's port must now be reserved.
	r.mu.RLock()
	_, reserved := r.reservedPorts[routeKey{netId: localNetId, port: clientPort}]
	r.mu.RUnlock()
	if !reserved {
		t.Error("client port not reserved after cleanup")
	}
}

// TestNotificationCleanupSkipsIdleClient verifies that a client with no tracked
// notifications neither sends a delete nor reserves its port.
func TestNotificationCleanupSkipsIdleClient(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	r.localNetId = localNetId

	clientPort := uint16(ams.AmsPortClientFirst)
	client := NewClient(nil, r)
	client.netId = localNetId
	client.port = clientPort

	// No server route and no notifications: cleanup must be a no-op. It must
	// not block or panic even though nothing can be forwarded.
	r.cleanupClientNotifications(client)

	r.mu.RLock()
	n := len(r.reservedPorts)
	r.mu.RUnlock()
	if n != 0 {
		t.Errorf("reserved ports = %d, want 0 for an idle client", n)
	}
}

/* ===================== PORT RESERVATION ===================== */

// TestAssignPortSkipsReserved verifies that a live reservation keeps a port out
// of the dynamic pool and an expired one releases it (router_specs.md §4.4).
func TestAssignPortSkipsReserved(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	r.localNetId = ams.NetId{192, 168, 1, 20, 1, 1}
	first := ams.AmsPortClientFirst

	// Reserve the first dynamic port for a minute.
	r.reservePort(routeKey{netId: r.localNetId, port: first}, time.Now().Add(time.Minute))

	r.mu.Lock()
	port, ok := r.assignPortLocked()
	r.mu.Unlock()
	if !ok || port != first+1 {
		t.Errorf("assigned port = %d (ok=%v), want %d", port, ok, first+1)
	}

	// Expire the first reservation; the next assignment must fall back to it
	// and prune the expired entry.
	r.mu.Lock()
	r.reservedPorts[routeKey{netId: r.localNetId, port: first}] = time.Now().Add(-time.Second)
	r.mu.Unlock()

	r.mu.Lock()
	port, ok = r.assignPortLocked()
	r.mu.Unlock()
	if !ok || port != first {
		t.Errorf("after expiry: assigned port = %d (ok=%v), want %d", port, ok, first)
	}
	r.mu.RLock()
	_, stillThere := r.reservedPorts[routeKey{netId: r.localNetId, port: first}]
	r.mu.RUnlock()
	if stillThere {
		t.Error("expired reservation was not pruned")
	}
}

/* ===================== END TO END ===================== */

// TestNotificationEndToEndCleanup drives the full path through the router: a
// client registers a device notification, the server answers with a handle, the
// client is killed, and the router must deliver a DeleteDeviceNotification to
// the server (router_specs.md §4.4 acceptance criteria).
//
// net.Pipe is synchronous, so every forwarded write blocks until the test
// reads the far end. The reads below are ordered to unblock the router's
// forwarding in turn: the response read frees the server's read loop, the
// request read frees the client's read loop so it can observe the disconnect.
func TestNotificationEndToEndCleanup(t *testing.T) {
	logger.GetLogger(t.TempDir(), 7)
	r := NewRouter()
	localNetId := ams.NetId{192, 168, 1, 20, 1, 1}
	r.localNetId = localNetId

	serverPort := uint16(25000)
	srvConn, srvPeer := net.Pipe()
	defer srvPeer.Close()
	srvClient := NewClient(srvConn, r)
	srvClient.netId = localNetId
	srvClient.port = serverPort
	if _, err := r.Register(localNetId, serverPort, srvClient); err != nil {
		t.Fatalf("register server: %v", err)
	}
	go srvClient.RunWithoutRegister()

	clientPort := uint16(ams.AmsPortClientFirst)
	cliConn, cliPeer := net.Pipe()
	cliClient := NewClient(cliConn, r)
	cliClient.netId = localNetId
	cliClient.port = clientPort
	if _, err := r.Register(localNetId, clientPort, cliClient); err != nil {
		t.Fatalf("register client: %v", err)
	}
	go cliClient.RunWithoutRegister()

	const handle = uint32(11)

	// 1. The client sends AddDeviceNotification; the router forwards it to the
	// server pipe, where this test answers it in step 2.
	addReq := buildAmsTcpFrame(
		ams.Address{NetId: localNetId, Port: clientPort},
		ams.Address{NetId: localNetId, Port: serverPort},
		ads.CmdAddNotification, ams.AmsStateRequest,
		le32s(0, 0, 4, uint32(ads.AdsTransServerOnCha), 0, 0),
	)
	if _, err := cliPeer.Write(addReq); err != nil {
		t.Fatalf("write add request: %v", err)
	}

	// 2. The server answers with the handle. The router records it on the
	// client (from the response) and forwards the response to the client pipe.
	addResp := buildAmsTcpFrame(
		ams.Address{NetId: localNetId, Port: serverPort},
		ams.Address{NetId: localNetId, Port: clientPort},
		ads.CmdAddNotification, ams.AmsStateResponse,
		le32s(0, handle), // [result=0][handle]
	)
	if _, err := srvPeer.Write(addResp); err != nil {
		t.Fatalf("write add response: %v", err)
	}

	// 3. Read the forwarded response on the client pipe: its arrival confirms
	// the router processed the response and recorded the handle.
	if _, err := readAMSTcpFrame(cliPeer, 2*time.Second); err != nil {
		t.Fatalf("read add response on client pipe: %v", err)
	}

	// 4. Read the forwarded request on the server pipe. This also frees the
	// client read loop so it returns to watching its own connection.
	if _, err := readAMSTcpFrame(srvPeer, 2*time.Second); err != nil {
		t.Fatalf("read add request on server pipe: %v", err)
	}

	// 5. Kill the client: its read loop sees EOF and the deferred shutdown runs
	// the notification cleanup.
	cliPeer.Close()

	// 6. The server pipe must receive a DeleteDeviceNotification for the handle.
	frame, err := readAMSTcpFrame(srvPeer, 2*time.Second)
	if err != nil {
		t.Fatalf("read cleanup delete: %v", err)
	}
	body := frame[ams.TcpHeaderSize:]
	if len(body) < ams.HeaderSize+4 {
		t.Fatalf("cleanup frame too short: %d bytes", len(body))
	}
	var hdr ams.Header
	if err := ams.DecodeInto(body, &hdr); err != nil {
		t.Fatalf("decode cleanup header: %v", err)
	}
	if hdr.CommandID != ads.CmdDeleteNotification {
		t.Errorf("command = 0x%04X, want 0x%04X", hdr.CommandID, ads.CmdDeleteNotification)
	}
	if hdr.StateFlags != ams.AmsStateRequest {
		t.Errorf("state flags = 0x%04X, want request", hdr.StateFlags)
	}
	if hdr.TargetPort != serverPort {
		t.Errorf("target port = %d, want %d", hdr.TargetPort, serverPort)
	}
	if hdr.SourcePort != clientPort {
		t.Errorf("source port = %d, want %d", hdr.SourcePort, clientPort)
	}
	if got := binary.LittleEndian.Uint32(body[ams.HeaderSize:]); got != handle {
		t.Errorf("deleted handle = %d, want %d", got, handle)
	}
}
