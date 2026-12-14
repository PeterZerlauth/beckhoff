package server

import (
	"encoding/binary"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

/* ===================== RESPONSE BUILDERS ===================== */

// respBuffer returns a pooled frame buffer for a response carrying payloadLen
// payload bytes: [TCP header][AMS header][payload]. Packets up to
// ams.MaxPooledBufferSize are served from the pool (zero allocations once
// warm); the connection recycles the buffer with ams.PutBuffer after
// sending.
func respBuffer(payloadLen int) []byte {
	return ams.GetBuffer(ams.TcpHeaderSize + ams.HeaderSize + payloadLen)
}

// beginFrame writes the AMS/TCP framing into out — the 6-byte TCP header
// (command word + LE32 length of everything that follows) and the 32-byte
// AMS response header answering req — and returns the zeroed payload area
// for the caller to fill. out must be a respBuffer(payloadLen).
//
// The command word and the payload are written explicitly even though a
// fresh buffer would already be zero: pooled buffers carry previous
// contents, and every field a response does not own must not leak them —
// the payload starts zeroed exactly as it did when responses were built
// with make.
func beginFrame(out []byte, req *ams.Header, cmd uint16, payloadLen int) []byte {
	binary.LittleEndian.PutUint16(out[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(out[2:6], uint32(ams.HeaderSize+payloadLen))

	payload := out[ams.TcpHeaderSize+ams.HeaderSize:]
	clear(payload)

	var resp ams.Header
	resp.TargetNetId = req.SourceNetId
	resp.TargetPort = req.SourcePort
	resp.SourceNetId = req.TargetNetId
	resp.SourcePort = req.TargetPort
	resp.CommandID = cmd
	resp.StateFlags = ams.AmsStateResponse
	resp.DataLength = uint32(payloadLen)
	resp.InvokeID = req.InvokeID
	resp.EncodeTo(out[ams.TcpHeaderSize:])

	return payload
}

func buildReadResponse(req *ams.Header, err ads.ErrorCode, data []byte) []byte {
	bodyLen := 8 + len(data)
	out := respBuffer(bodyLen)
	p := beginFrame(out, req, ads.CmdRead, bodyLen)

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(len(data)))
	copy(p[8:], data)

	return out
}

func buildWriteResponse(req *ams.Header, err ads.ErrorCode) []byte {
	out := respBuffer(4)
	p := beginFrame(out, req, ads.CmdWrite, 4)
	binary.LittleEndian.PutUint32(p[0:4], uint32(err))

	return out
}

func buildWriteControlResponse(req *ams.Header, err ads.ErrorCode) []byte {
	out := respBuffer(4)
	p := beginFrame(out, req, ads.CmdWriteControl, 4)
	binary.LittleEndian.PutUint32(p[0:4], uint32(err))

	return out
}

func buildReadWriteResponse(req *ams.Header, err ads.ErrorCode, data []byte) []byte {
	bodyLen := 8 + len(data)
	out := respBuffer(bodyLen)
	p := beginFrame(out, req, ads.CmdReadWrite, bodyLen)

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(len(data)))
	copy(p[8:], data)

	return out
}

// buildAddNotificationResponse answers an AddDeviceNotification request:
// Result (4 bytes) followed by the Notification Handle (4 bytes).
func buildAddNotificationResponse(req *ams.Header, err ads.ErrorCode, handle uint32) []byte {
	out := respBuffer(8)
	p := beginFrame(out, req, ads.CmdAddNotification, 8)

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], handle)

	return out
}

// buildDeleteNotificationResponse answers a DeleteDeviceNotification request:
// Result (4 bytes).
func buildDeleteNotificationResponse(req *ams.Header, err ads.ErrorCode) []byte {
	out := respBuffer(4)
	p := beginFrame(out, req, ads.CmdDeleteNotification, 4)
	binary.LittleEndian.PutUint32(p[0:4], uint32(err))

	return out
}

/* ===================== DEVICE INFO ===================== */

func (s *Server) buildReadDeviceInfo(h *ams.Header, name string, major, minor byte, build uint16) []byte {
	out := respBuffer(24)
	p := beginFrame(out, h, ads.CmdReadDeviceInfo, 24)

	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	p[4] = major
	p[5] = minor
	binary.LittleEndian.PutUint16(p[6:8], build)

	// copy truncates to the 16-byte name field.
	copy(p[8:], name)

	return out
}

func (s *Server) buildReadState(h *ams.Header) []byte {
	s.mu.RLock()
	state := s.state
	deviceState := s.deviceState
	s.mu.RUnlock()

	out := respBuffer(8)
	p := beginFrame(out, h, ads.CmdReadState, 8)

	binary.LittleEndian.PutUint32(p[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint16(p[4:6], uint16(state))
	binary.LittleEndian.PutUint16(p[6:8], uint16(deviceState))

	return out
}
