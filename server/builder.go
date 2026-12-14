package server

import (
	"encoding/binary"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/ams"
)

/* ===================== RESPONSE BUILDERS ===================== */

func buildReadResponse(req *ams.Header, err ads.ErrorCode, data []byte) []byte {
	body := make([]byte, 8+len(data))

	binary.LittleEndian.PutUint32(body[0:4], uint32(err))
	binary.LittleEndian.PutUint32(body[4:8], uint32(len(data)))
	copy(body[8:], data)

	return buildAms(req, ads.CmdRead, body)
}

func buildWriteResponse(req *ams.Header, err ads.ErrorCode) []byte {
	var body [4]byte
	binary.LittleEndian.PutUint32(body[:], uint32(err))

	return buildAms(req, ads.CmdWrite, body[:])
}

func buildWriteControlResponse(req *ams.Header, err ads.ErrorCode) []byte {
	var body [4]byte
	binary.LittleEndian.PutUint32(body[:], uint32(err))

	return buildAms(req, ads.CmdWriteControl, body[:])
}

func buildReadWriteResponse(req *ams.Header, err ads.ErrorCode, data []byte) []byte {
	body := make([]byte, 8+len(data))

	binary.LittleEndian.PutUint32(body[0:4], uint32(err))
	binary.LittleEndian.PutUint32(body[4:8], uint32(len(data)))
	copy(body[8:], data)

	return buildAms(req, ads.CmdReadWrite, body)
}

// buildAddNotificationResponse answers an AddDeviceNotification request:
// Result (4 bytes) followed by the Notification Handle (4 bytes).
func buildAddNotificationResponse(req *ams.Header, err ads.ErrorCode, handle uint32) []byte {
	var body [8]byte
	binary.LittleEndian.PutUint32(body[0:4], uint32(err))
	binary.LittleEndian.PutUint32(body[4:8], handle)

	return buildAms(req, ads.CmdAddNotification, body[:])
}

// buildDeleteNotificationResponse answers a DeleteDeviceNotification request:
// Result (4 bytes).
func buildDeleteNotificationResponse(req *ams.Header, err ads.ErrorCode) []byte {
	var body [4]byte
	binary.LittleEndian.PutUint32(body[0:4], uint32(err))

	return buildAms(req, ads.CmdDeleteNotification, body[:])
}

/* ===================== DEVICE INFO ===================== */

func (s *Server) buildReadDeviceInfo(h *ams.Header, name string, major, minor byte, build uint16) []byte {

	var body [24]byte

	binary.LittleEndian.PutUint32(body[0:4], uint32(ads.NoError))
	body[4] = major
	body[5] = minor
	binary.LittleEndian.PutUint16(body[6:8], build)

	n := []byte(name)
	if len(n) > 16 {
		n = n[:16]
	}
	copy(body[8:], n)

	return buildAms(h, ads.CmdReadDeviceInfo, body[:])
}

func (s *Server) buildReadState(h *ams.Header) []byte {
	s.mu.RLock()
	state := s.state
	deviceState := s.deviceState
	s.mu.RUnlock()

	var body [8]byte

	binary.LittleEndian.PutUint32(body[0:4], uint32(ads.NoError))
	binary.LittleEndian.PutUint16(body[4:6], uint16(state))
	binary.LittleEndian.PutUint16(body[6:8], deviceState)

	return buildAms(h, ads.CmdReadState, body[:])
}

/* ===================== CORE AMS BUILDER ===================== */

func buildAms(req *ams.Header, cmd uint16, payload []byte) []byte {

	resp := &ams.Header{
		TargetNetId: req.SourceNetId,
		TargetPort:  req.SourcePort,

		SourceNetId: req.TargetNetId,
		SourcePort:  req.TargetPort,

		CommandID:  cmd,
		StateFlags: ams.AmsStateResponse,

		DataLength: uint32(len(payload)),
		ErrorCode:  0,
		InvokeID:   req.InvokeID,
	}

	return frame(resp, payload)
}

// buildNotificationFrame builds an unsolicited server→client AMS/TCP frame
// for a device notification (command 0x0008). The official TwinCAT stack
// sends notifications as *requests* (state flags 0x0004): the official
// client dispatches command 8 only from its request path and silently
// drops response-flagged frames. InvokeID stays 0; clients dispatch it by
// its command ID.
func buildNotificationFrame(targetNetId ams.NetId, targetPort uint16, sourceNetId ams.NetId, sourcePort uint16, payload []byte) []byte {
	return frame(&ams.Header{
		TargetNetId: targetNetId,
		TargetPort:  targetPort,

		SourceNetId: sourceNetId,
		SourcePort:  sourcePort,

		CommandID:  ads.CmdNotification,
		StateFlags: ams.AmsStateRequest,

		DataLength: uint32(len(payload)),
		ErrorCode:  0,
		InvokeID:   0,
	}, payload)
}

// frame wraps an AMS header and payload in one AMS/TCP frame: the 6-byte TCP
// header (reserved LE16 zero + LE32 length of everything that follows) plus
// the 32-byte AMS header and the payload. The whole frame is assembled in a
// single allocation; the header is written straight into it.
func frame(h *ams.Header, payload []byte) []byte {
	out := make([]byte, ams.TcpHeaderSize+ams.HeaderSize+len(payload))

	binary.LittleEndian.PutUint32(out[2:6], uint32(ams.HeaderSize+len(payload)))
	h.EncodeTo(out[ams.TcpHeaderSize:])
	copy(out[ams.TcpHeaderSize+ams.HeaderSize:], payload)

	return out
}
