package server

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

type Server struct {
	conn *ams.Connection
	name string

	state       ads.ADSState
	deviceState uint16

	mu sync.RWMutex

	log *slog.Logger

	OnRead      func(uint32, uint32, []byte) ads.ErrorCode
	OnWrite     func(uint32, uint32, []byte) ads.ErrorCode
	OnReadWrite func(uint32, uint32, []byte, []byte) ads.ErrorCode

	// OnClientDisconnect, when set, runs when a client that talked to this
	// server disconnects. The Go router announces it with a router note
	// (ams.RouterNotePeerClosed) — a Go-stack extension: official routers
	// never send it, so the hook needs a Go router in the path. The server
	// reaps the client's device notifications automatically. The hook runs on
	// the reader goroutine and must not block.
	OnClientDisconnect func(netId ams.NetId, port uint16)

	// symRead, when set, is consulted before OnRead by the notification sample
	// read path (readSample). It serves synthetic index groups that no data
	// callback backs, like the symbol version (ADSIGRP_SYM_VERSION). It runs
	// under s.mu, like OnRead.
	symRead func(indexGroup, indexOffset uint32, buf []byte) (ads.ErrorCode, bool)

	// symNotifRead serves the sample reads of symbol-handle device
	// notifications; SymbolicServer wires it to OnReadSymbol. When it
	// declines, the raw OnRead serves the sample. It runs under s.mu, like
	// OnRead.
	symNotifRead func(sym Symbol, buf []byte) (ads.ErrorCode, bool)

	// Device notifications registered by connected clients, guarded by
	// notifMu. notifCount mirrors len(notifs) atomically, so the write hot
	// path skips the notification lock while none is registered.
	notifMu    sync.Mutex
	notifs     map[uint32]*deviceNotification
	notifCount atomic.Int32
	nextHandle uint32
}

// deviceNotification is one registered AddDeviceNotification: samples are
// read back through OnRead and pushed to the registering client.
type deviceNotification struct {
	handle    uint32
	group     uint32
	offset    uint32
	length    uint32
	transMode ads.AdsTransMode
	cycleTime time.Duration // SERVERCYCLE only

	targetNetId ams.NetId
	targetPort  uint16

	// sym, when non-nil, marks a symbol-handle registration
	// (ADSIGRP_SYM_VALBYHND): sample reads go through the symbol callback
	// with a fallback to OnRead. Releasing the symbol tears the
	// notification down.
	sym *Symbol

	// baseline is the last sample sent (change detection in SERVERONCHA mode).
	baseline    []byte
	hasBaseline bool

	// stopped guards the one-time teardown so delete and Stop cannot
	// double-close.
	stopped bool
	done    chan struct{}
	ticker  *time.Ticker
}

func NewServer(port uint16, name string) *Server {
	log := logger.GetLogger("", 7).Log()

	s := &Server{
		name:   name,
		state:  ads.STATE_RUN,
		log:    log,
		notifs: make(map[uint32]*deviceNotification),
	}

	s.conn = ams.NewConnection(port, s, s.log)
	s.conn.SetNoteHandler(s.handleRouterNote)
	return s
}

func (s *Server) Start() error {
	if err := s.conn.Start(); err != nil {
		s.log.Error("Ads server start failed", "error", err)
		return err
	}

	s.log.Info("Ads server started", "netid", s.conn.NetId(), "port", s.conn.Port())
	return nil
}

// SetRouterAddress overrides the router endpoint (host:port) this server
// connects to. Must be called before Start.
func (s *Server) SetRouterAddress(addr string) {
	s.conn.SetRouterAddress(addr)
}

// SetState sets the ADS state reported to ReadState requests; the default is
// ads.STATE_RUN. Invalid states are ignored. State-change notifications
// registered on IgrpDeviceData fire when the state changes.
func (s *Server) SetState(state ads.ADSState) {
	if state >= ads.STATE_MAXSTATES {
		return
	}
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
	s.checkNotifications(ads.IgrpDeviceData, 0)
}

// SetDeviceState sets the device state word reported alongside the ADS state;
// the default is 0. Its meaning is device-specific. State-change
// notifications registered on IgrpDeviceData fire when it changes.
func (s *Server) SetDeviceState(deviceState uint16) {
	s.mu.Lock()
	s.deviceState = deviceState
	s.mu.Unlock()
	s.checkNotifications(ads.IgrpDeviceData, 0)
}

func (s *Server) Stop() {
	s.log.Info("Ads server stop")
	s.stopAllNotifications()

	// Snapshot and clear the connection under s.mu so a concurrent push
	// cannot race; closing happens outside the lock.
	s.mu.Lock()
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()
	if conn != nil {
		conn.Close()
	}

	logger.GetLogger("", 7).Close()
}

// stopAllNotifications tears down every registered device notification
// (cycle tickers included).
func (s *Server) stopAllNotifications() {
	s.notifMu.Lock()
	defer s.notifMu.Unlock()
	for _, n := range s.notifs {
		s.teardownLocked(n)
	}
	s.notifs = make(map[uint32]*deviceNotification)
}

// teardownLocked stops the notification's cycle ticker and unblocks its push
// goroutine. The caller must hold notifMu; teardownLocked is idempotent.
func (s *Server) teardownLocked(n *deviceNotification) {
	if n.stopped {
		return
	}
	n.stopped = true
	if n.ticker != nil {
		n.ticker.Stop()
	}
	if n.done != nil {
		close(n.done)
	}
	// Recycle the baseline: pushes carry their own copy, and the caller
	// holds notifMu.
	if n.baseline != nil {
		allocator.PutBuffer(n.baseline)
		n.baseline = nil
	}
	s.notifCount.Add(-1)
}

func (s *Server) Close() {
	s.log.Info("Ads server close")

	s.mu.Lock()
	conn := s.conn
	s.conn = nil
	s.mu.Unlock()
	if conn != nil {
		conn.Close()
	}

	logger.GetLogger("", 7).Close()
}

/* ===================== PACKET HANDLER ===================== */

func (s *Server) HandlePacket(amsPackage []byte) ([]byte, error) {

	if len(amsPackage) < ams.HeaderSize {
		s.log.Error("AMS package too small", "len", len(amsPackage))
		return nil, nil
	}

	// Decode into a stack header: it never escapes to the heap.
	var header ams.Header
	if err := ams.DecodeInto(amsPackage, &header); err != nil {
		s.log.Error("Ams Packet decoding failed", "error", err)
		return nil, err
	}

	req := amsPackage[ams.HeaderSize:]

	switch header.CommandID {

	case ads.CmdReadDeviceInfo:
		return s.buildReadDeviceInfo(&header, s.name, 1, 2, 3), nil

	case ads.CmdReadState:
		return s.buildReadState(&header), nil

	case ads.CmdRead:
		return s.handleRead(&header, req), nil

	case ads.CmdWrite:
		return s.handleWrite(&header, req), nil

	case ads.CmdReadWrite:
		return s.handleReadWrite(&header, req), nil

	case ads.CmdWriteControl:
		return s.handleWriteControl(&header, req), nil

	case ads.CmdAddNotification:
		return s.handleAddDeviceNotification(&header, req), nil

	case ads.CmdDeleteNotification:
		return s.handleDeleteDeviceNotification(&header, req), nil
	}

	s.log.Warn("unknown command", "cmd", header.CommandID)
	return nil, nil
}

/* ===================== COMMAND HANDLERS ===================== */

func (s *Server) handleRead(header *ams.Header, req []byte) []byte {
	if len(req) < 12 {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	indexGroup := binary.LittleEndian.Uint32(req[0:4])
	indexOffset := binary.LittleEndian.Uint32(req[4:8])
	length := binary.LittleEndian.Uint32(req[8:12])

	// A read larger than a packet can never be answered; reject instead of
	// allocating.
	if length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	// The response buffer doubles as the OnRead target: one pooled
	// allocation.
	out := respBuffer(8 + int(length))
	p := beginFrame(out, header, ads.CmdRead, 8+int(length))
	data := p[8:]

	s.mu.RLock()
	var err ads.ErrorCode
	if s.OnRead != nil {
		err = s.OnRead(indexGroup, indexOffset, data)
	} else {
		err = ads.DeviceInvalidOffset
		s.log.Error("OnRead not implemented")
	}
	s.mu.RUnlock()

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(length))

	return out
}

func (s *Server) handleWrite(header *ams.Header, req []byte) []byte {
	if len(req) < 12 {
		return buildWriteResponse(header, ads.DeviceInvalidSize)
	}

	indexGroup := binary.LittleEndian.Uint32(req[0:4])
	indexOffset := binary.LittleEndian.Uint32(req[4:8])
	length := binary.LittleEndian.Uint32(req[8:12])

	if uint64(length) > uint64(len(req)-12) {
		return buildWriteResponse(header, ads.DeviceInvalidSize)
	}

	data := req[12 : 12+length]

	s.mu.Lock()
	var err ads.ErrorCode
	if s.OnWrite != nil {
		err = s.OnWrite(indexGroup, indexOffset, data)
	} else {
		err = ads.DeviceInvalidOffset
		s.log.Error("OnWrite not implemented")
	}
	s.mu.Unlock()

	// Fire on-change device notifications monitoring the written address.
	if err == ads.NoError {
		s.checkNotifications(indexGroup, indexOffset)
	}

	return buildWriteResponse(header, err)
}

func (s *Server) handleReadWrite(header *ams.Header, req []byte) []byte {
	if len(req) < 16 {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	indexGroup := binary.LittleEndian.Uint32(req[0:4])
	indexOffset := binary.LittleEndian.Uint32(req[4:8])
	readLen := binary.LittleEndian.Uint32(req[8:12])
	writeLen := binary.LittleEndian.Uint32(req[12:16])

	// readLen bounds the response allocation, writeLen the request slice.
	if readLen > ams.MaxPacketSize || uint64(writeLen) > uint64(len(req)-16) {
		return buildReadWriteResponse(header, ads.DeviceInvalidSize, nil)
	}

	writeData := req[16 : 16+writeLen]

	// The response buffer doubles as the read target: one pooled
	// allocation.
	out := respBuffer(8 + int(readLen))
	p := beginFrame(out, header, ads.CmdReadWrite, 8+int(readLen))
	readData := p[8:]

	s.mu.Lock()
	var err ads.ErrorCode
	if s.OnReadWrite != nil {
		err = s.OnReadWrite(indexGroup, indexOffset, readData, writeData)
	} else {
		err = ads.DeviceInvalidOffset
		s.log.Error("OnReadWrite not implemented")
	}
	s.mu.Unlock()

	// Fire on-change device notifications monitoring the written address.
	if err == ads.NoError {
		s.checkNotifications(indexGroup, indexOffset)
	}

	binary.LittleEndian.PutUint32(p[0:4], uint32(err))
	binary.LittleEndian.PutUint32(p[4:8], uint32(readLen))

	return out
}

func (s *Server) handleWriteControl(header *ams.Header, req []byte) []byte {
	if len(req) < 2 {
		return buildWriteControlResponse(header, ads.DeviceInvalidSize)
	}

	// Official request layout: [adsState u16][deviceState u16][length u32];
	// the device word is optional (older clients send the state alone).
	state := ads.ADSState(binary.LittleEndian.Uint16(req[0:2]))
	var deviceState uint16
	hasDevice := len(req) >= 4
	if hasDevice {
		deviceState = binary.LittleEndian.Uint16(req[2:4])
	}

	s.mu.Lock()
	var err ads.ErrorCode
	if state < ads.STATE_MAXSTATES {
		s.state = state
		if hasDevice {
			s.deviceState = deviceState
		}
		err = ads.NoError
	} else {
		err = ads.DeviceInvalidSize
	}
	s.mu.Unlock()

	if err == ads.NoError {
		// State-change notifications watch IgrpDeviceData.
		s.checkNotifications(ads.IgrpDeviceData, 0)
	}

	return buildWriteControlResponse(header, err)
}

/* ===================== DEVICE NOTIFICATIONS ===================== */

// handleAddDeviceNotification implements ADS Add Device Notification
// (command 0x0006; request layout in specs/README.md §4). SERVERONCHA fires
// when the monitored data changes (checked after every successful write to
// it); SERVERCYCLE fires every cycle time.
func (s *Server) handleAddDeviceNotification(header *ams.Header, req []byte) []byte {
	if len(req) < 24 {
		return buildAddNotificationResponse(header, ads.DeviceInvalidSize, 0)
	}

	group := binary.LittleEndian.Uint32(req[0:4])
	offset := binary.LittleEndian.Uint32(req[4:8])
	length := binary.LittleEndian.Uint32(req[8:12])
	transMode := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16]))
	// Max delay and cycle time are 100ns ticks on the wire; the official
	// client sends value * 10000. Convert to milliseconds.
	cycleMS := binary.LittleEndian.Uint32(req[20:24]) / 10000

	n, code := s.registerNotification(header, nil, group, offset, length, transMode, cycleMS)
	if code != ads.NoError {
		return buildAddNotificationResponse(header, code, 0)
	}
	return buildAddNotificationResponse(header, ads.NoError, n.handle)
}

// registerNotification validates and registers a device notification,
// establishes the on-change baseline (or starts the cycle push), and returns
// the notification plus the result code for the response. sym, when non-nil,
// attaches a symbol-handle registration (ADSIGRP_SYM_VALBYHND).
func (s *Server) registerNotification(header *ams.Header, sym *Symbol, group, offset, length uint32, transMode ads.AdsTransMode, cycleMS uint32) (*deviceNotification, ads.ErrorCode) {
	if length == 0 {
		return nil, ads.DeviceInvalidSize
	}
	if length > ams.MaxPacketSize {
		// Official code for an oversized notification.
		return nil, ads.DeviceInvalidWatchsize
	}
	if group == ads.IgrpDeviceData && length != 4 {
		// The device state data is exactly 4 bytes.
		return nil, ads.DeviceInvalidSize
	}

	switch transMode {
	case ads.AdsTransNoTrans, ads.AdsTransServerCycle, ads.AdsTransServerOnCha:
	default:
		// Client-driven modes are not supported by this server.
		return nil, ads.DeviceTransModeNotSupported
	}
	if transMode == ads.AdsTransServerCycle && cycleMS == 0 {
		return nil, ads.DeviceInvalidSize
	}

	n := &deviceNotification{
		sym:         sym,
		group:       group,
		offset:      offset,
		length:      length,
		transMode:   transMode,
		cycleTime:   time.Duration(cycleMS) * time.Millisecond,
		targetNetId: header.SourceNetId,
		targetPort:  header.SourcePort,
	}

	s.notifMu.Lock()
	s.nextHandle++
	n.handle = s.nextHandle
	s.notifs[n.handle] = n
	s.notifCount.Add(1)
	s.notifMu.Unlock()

	// On-change: snapshot the current value as the baseline and send nothing;
	// the first push happens on the first real change.
	if transMode == ads.AdsTransServerOnCha {
		if buf, code := s.readSample(n); code == ads.NoError {
			s.notifMu.Lock()
			n.baseline = buf
			n.hasBaseline = true
			s.notifMu.Unlock()
		}
	}

	// Cycle mode: push a sample every cycle time.
	if transMode == ads.AdsTransServerCycle {
		s.startCyclePush(n)
	}

	s.log.Info("Device notification registered",
		"handle", n.handle,
		"ig", group,
		"io", offset,
		"len", length,
		"mode", uint32(transMode),
	)

	return n, ads.NoError
}

// handleDeleteDeviceNotification implements ADS Delete Device Notification
// (command 0x0007): the request carries the handle, the response a result
// code.
func (s *Server) handleDeleteDeviceNotification(header *ams.Header, req []byte) []byte {
	if len(req) < 4 {
		return buildDeleteNotificationResponse(header, ads.DeviceInvalidSize)
	}
	handle := binary.LittleEndian.Uint32(req[0:4])

	if !s.deleteNotification(handle) {
		// Official code for a stale or unknown handle.
		return buildDeleteNotificationResponse(header, ads.DeviceNotifyHandleInvalid)
	}

	s.log.Info("Device notification deleted", "handle", handle)
	return buildDeleteNotificationResponse(header, ads.NoError)
}

// deleteNotification removes the notification with the given handle, if it
// exists, and tears its state down. It returns whether it existed.
func (s *Server) deleteNotification(handle uint32) bool {
	s.notifMu.Lock()
	n, ok := s.notifs[handle]
	if ok {
		delete(s.notifs, handle)
		s.teardownLocked(n)
	}
	s.notifMu.Unlock()
	return ok
}

// handleRouterNote processes a router note: a peer-closed note fires
// OnClientDisconnect and reaps the disconnecting endpoint's notifications
// (otherwise they would push samples to a dead address). Unknown notes are
// logged and dropped.
func (s *Server) handleRouterNote(payload []byte) {
	netId, port, ok := ams.ParseRouterNotePeerClosed(payload)
	if !ok {
		s.log.Warn("unknown router note", "len", len(payload))
		return
	}

	s.log.Info("Client disconnected", "netid", netId, "port", port)

	// Reap before the hook: when user code runs, the orphaned
	// notifications are already gone.
	s.reapNotificationsFor(netId, port)

	// The hook runs outside the server lock; user code may block.
	s.mu.RLock()
	hook := s.OnClientDisconnect
	s.mu.RUnlock()
	if hook != nil {
		hook(netId, port)
	}
}

// reapNotificationsFor tears down the device notifications registered by one
// endpoint, so they stop pushing to a dead AMS address.
func (s *Server) reapNotificationsFor(netId ams.NetId, port uint16) {
	s.notifMu.Lock()
	stale := make([]uint32, 0, s.notifCount.Load())
	for h, n := range s.notifs {
		if n.targetNetId == netId && n.targetPort == port {
			stale = append(stale, h)
		}
	}
	s.notifMu.Unlock()

	for _, h := range stale {
		s.deleteNotification(h)
	}
}

// NotifyChange fires the on-change device notifications registered for the
// given index group/offset. Call it when the server's own data changes;
// writes from clients already fire this automatically.
func (s *Server) NotifyChange(indexGroup, indexOffset uint32) {
	s.checkNotifications(indexGroup, indexOffset)
}

// checkNotifications fires all on-change notifications monitoring the given
// address: it reads the current sample and pushes it when it differs from the
// last sample sent.
func (s *Server) checkNotifications(group, offset uint32) {
	// Fast path: the atomic count keeps the notification lock off the write
	// hot path while none is registered.
	if s.notifCount.Load() == 0 {
		return
	}

	type pending struct {
		n    *deviceNotification
		data []byte // push-dedicated sample copy, recycled after the push
	}

	// A check normally matches zero or one notification; the stack slice
	// keeps that case allocation-free.
	var stack [8]pending
	toPush := stack[:0]

	s.notifMu.Lock()
	for _, n := range s.notifs {
		if n.transMode != ads.AdsTransServerOnCha || n.group != group || n.offset != offset {
			continue
		}
		buf, code := s.readSample(n)
		if code != ads.NoError {
			// readSample recycles the buffer on error; a silent skip
			// would hide misconfigured registrations.
			s.log.Warn("device notification sample read failed",
				"handle", n.handle,
				"group", n.group,
				"offset", n.offset,
				"length", n.length,
				"error", code,
			)
			continue
		}
		if n.hasBaseline && bytes.Equal(n.baseline, buf) {
			allocator.PutBuffer(buf) // unchanged: recycle the sample right away
			continue
		}

		// Changed: the push gets its own copy, so a later change can recycle
		// the baseline while this push is in flight. Under this lock only
		// the baseline slot still references the old baseline.
		push := allocator.GetBuffer(len(buf))
		copy(push, buf)
		if n.baseline != nil {
			allocator.PutBuffer(n.baseline)
		}
		n.baseline = buf
		n.hasBaseline = true
		toPush = append(toPush, pending{n: n, data: push})
	}
	s.notifMu.Unlock()

	for _, p := range toPush {
		s.pushNotification(p.n, p.data)
		allocator.PutBuffer(p.data)
	}
}

// startCyclePush runs the periodic push goroutine of a SERVERCYCLE
// notification.
func (s *Server) startCyclePush(n *deviceNotification) {
	n.ticker = time.NewTicker(n.cycleTime)
	n.done = make(chan struct{})

	go func() {
		for {
			select {
			case <-n.done:
				return
			case <-n.ticker.C:
				buf, code := s.readSample(n)
				if code != ads.NoError {
					continue
				}
				s.pushNotification(n, buf)
				// No baseline: the push copied the sample; recycle.
				allocator.PutBuffer(buf)
			}
		}
	}()
}

// readSample reads n.length bytes of the monitored data. Device state
// registrations (IgrpDeviceData) read the server's own state fields;
// everything else goes through the symRead hook (if set), then
// symNotifRead for symbol-handle registrations, then OnRead — all under
// s.mu.RLock.
//
// The sample comes from the ams buffer pool: on success the caller owns it
// (retain it or PutBuffer); on error it is recycled here and nil returned.
func (s *Server) readSample(n *deviceNotification) ([]byte, ads.ErrorCode) {
	buf := allocator.GetBuffer(int(n.length))

	s.mu.RLock()
	if n.group == ads.IgrpDeviceData {
		// The state data is exactly 4 bytes (registration enforces this):
		// [adsState u16][deviceState u16].
		binary.LittleEndian.PutUint16(buf[0:2], uint16(s.state))
		binary.LittleEndian.PutUint16(buf[2:4], s.deviceState)
		s.mu.RUnlock()
		return buf, ads.NoError
	}

	var err ads.ErrorCode
	handled := false
	if s.symRead != nil {
		if code, ok := s.symRead(n.group, n.offset, buf); ok {
			err, handled = code, true
		}
	}
	// Symbol-handle registrations read through the symbol callback; a
	// declining hook falls through to OnRead.
	if !handled && n.sym != nil && s.symNotifRead != nil {
		if code, ok := s.symNotifRead(*n.sym, buf); ok {
			err, handled = code, true
		}
	}
	if !handled {
		if onRead := s.OnRead; onRead != nil {
			err = onRead(n.group, n.offset, buf)
		} else {
			err = ads.DeviceInvalidOffset
		}
	}
	s.mu.RUnlock()

	if err != ads.NoError {
		allocator.PutBuffer(buf)
		return nil, err
	}
	return buf, ads.NoError
}

// pushNotification sends one sample to the registering client as an official
// ADS Device Notification (command 0x0008; wire layout in specs/README.md
// §4). A failed push removes the notification so it cannot leak.
func (s *Server) pushNotification(n *deviceNotification, data []byte) {
	s.notifMu.Lock()
	_, stillRegistered := s.notifs[n.handle]
	s.notifMu.Unlock()
	if !stillRegistered {
		return
	}

	// Snapshot the connection under s.mu: Stop may nil it concurrently.
	s.mu.RLock()
	conn := s.conn
	s.mu.RUnlock()
	if conn == nil {
		return
	}

	// One pooled buffer carries the whole frame. Notifications travel as
	// requests (state flags 0x0004): the official client dispatches command 8
	// only from its request path and drops response-flagged frames.
	streamLen := ads.NotificationStreamSize(len(data))
	out := allocator.GetBuffer(ams.TcpHeaderSize + ams.HeaderSize + streamLen)

	binary.LittleEndian.PutUint16(out[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(out[2:6], uint32(ams.HeaderSize+streamLen))
	var h ams.Header
	h.TargetNetId = n.targetNetId
	h.TargetPort = n.targetPort
	h.SourceNetId = conn.NetId()
	h.SourcePort = conn.Port()
	h.CommandID = ads.CmdNotification
	h.StateFlags = ams.AmsStateRequest
	h.DataLength = uint32(streamLen)
	h.EncodeTo(out[ams.TcpHeaderSize:])

	ads.BuildNotificationStreamInto(out[ams.TcpHeaderSize+ams.HeaderSize:],
		filetimeNow(), ads.NotificationSample{Handle: n.handle, Data: data})

	err := conn.Push(out)
	allocator.PutBuffer(out)
	if err != nil {
		s.log.Warn("Device notification push failed, deleting notification",
			"handle", n.handle,
			"error", err,
		)
		s.notifMu.Lock()
		if cur, ok := s.notifs[n.handle]; ok && cur == n {
			delete(s.notifs, n.handle)
			s.teardownLocked(n)
		}
		s.notifMu.Unlock()
	}
}

// filetimeNow returns the current time as a Windows FILETIME: 100ns ticks
// since 1601-01-01 UTC.
func filetimeNow() uint64 {
	const windowsToUnix = 116444736000000000 // 100ns ticks between 1601 and 1970
	return uint64(time.Now().UnixNano()/100) + windowsToUnix
}
