package server

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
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

	// OnClientDisconnect, when set, is invoked when a client that talked
	// to this server disconnects — the Go counterpart of a per-client
	// lifecycle hook. The router announces the disconnect with a router
	// note (ams.RouterNotePeerClosed, a Go-stack extension: official
	// routers never send it), so the hook needs a Go router in the path;
	// against an official router it never fires. Besides the hook, the
	// server reaps the disconnecting client's device notifications
	// automatically — without that they would push samples to a dead
	// address forever. It runs on the connection's reader goroutine and
	// must not block.
	OnClientDisconnect func(netId ams.NetId, port uint16)

	// symRead, when set, is consulted before OnRead by the notification
	// sample read path (readSample), which internal pushes go through and
	// which SymbolicServer cannot intercept at packet level. It serves
	// synthetic index groups that no data callback backs — the symbol
	// version (ADSIGRP_SYM_VERSION) — and reports whether it handled the
	// read. It runs under s.mu, like OnRead.
	symRead func(indexGroup, indexOffset uint32, buf []byte) (ads.ErrorCode, bool)

	// symNotifRead, when set, serves the sample reads of symbol-handle
	// device notifications (registrations with a symbol attached): it
	// receives the symbol recorded at registration and the buffer to fill,
	// and reports whether it handled the read. SymbolicServer wires it to
	// OnReadSymbol; when the hook declines, the raw OnRead serves the
	// sample. It runs under s.mu, like OnRead.
	symNotifRead func(sym Symbol, buf []byte) (ads.ErrorCode, bool)

	// Device notifications registered by connected clients, guarded by
	// notifMu. notifCount mirrors len(notifs) atomically so the write hot
	// path can skip the notification lock entirely while no notification
	// is registered; it is updated under notifMu wherever notifs changes.
	notifMu    sync.Mutex
	notifs     map[uint32]*deviceNotification
	notifCount atomic.Int32
	nextHandle uint32
}

// deviceNotification is one registered AddDeviceNotification. Samples are
// read back through the server's OnRead callback and pushed to the client
// that registered the notification (identified by its AMS source address).
type deviceNotification struct {
	handle    uint32
	group     uint32
	offset    uint32
	length    uint32
	transMode ads.AdsTransMode
	cycleTime time.Duration // SERVERCYCLE only

	targetNetId ams.NetId
	targetPort  uint16

	// sym, when non-nil, marks this notification as registered on a symbol
	// handle (ADSIGRP_SYM_VALBYHND): sample reads go through the symbol
	// read callback (symNotifRead) with a fallback to the raw OnRead (see
	// readSample), so a server that only provides symbol callbacks still
	// pushes. It records the symbol's address and metadata at registration
	// time; releasing the symbol handle or removing the symbol tears the
	// notification down through the registering SymbolicServer.
	sym *Symbol

	// baseline is the last sample sent, used for change detection in
	// SERVERONCHA mode.
	baseline    []byte
	hasBaseline bool

	// stopped guards the one-time teardown (ticker + done) so the delete
	// handler and Stop cannot double-close.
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

// SetRouterAddress overrides the AMS router endpoint (host:port) this server
// connects to. Use it when the router is configured with a non-default
// TcpPort. Must be called before Start.
func (s *Server) SetRouterAddress(addr string) {
	s.conn.SetRouterAddress(addr)
}

// SetState sets the ADS state this server reports to ReadState requests
// (ads.CmdReadState); the default is ads.STATE_RUN. Invalid states
// (>= ads.STATE_MAXSTATES) are ignored. Use it to simulate different device
// states, the Go counterpart of the C# OnReadDeviceStateAsync override.
func (s *Server) SetState(state ads.ADSState) {
	if state >= ads.STATE_MAXSTATES {
		return
	}
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
}

// SetDeviceState sets the device state word reported alongside the ADS state
// by ReadState requests; the default is 0. The meaning of the word is
// device-specific (in TwinCAT it reflects the controller state).
func (s *Server) SetDeviceState(deviceState uint16) {
	s.mu.Lock()
	s.deviceState = deviceState
	s.mu.Unlock()
}

func (s *Server) Stop() {
	s.log.Info("Ads server stop")
	s.stopAllNotifications()

	// Snapshot and clear the connection under s.mu so a concurrent
	// notification push cannot race with the nil assignment; closing the
	// connection itself happens outside the lock.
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
// (cycle tickers included). Used by Stop.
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
	// Recycle the baseline sample buffer: pushes carry a dedicated copy, so
	// from here on only the baseline slot references it, and the caller
	// holds notifMu.
	if n.baseline != nil {
		ams.PutBuffer(n.baseline)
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

	// Decode into a stack header: handlers only read fields to build their
	// synchronous response, so the header never escapes to the heap.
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

	// A read larger than a packet can never be answered — the response
	// would not fit a frame either — so reject it instead of allocating.
	if length > ams.MaxPacketSize {
		return buildReadResponse(header, ads.DeviceInvalidSize, nil)
	}

	// The response buffer doubles as the OnRead target: one pooled
	// allocation per read, no intermediate buffer.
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
	// allocation per request, no intermediate buffer.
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

	state := ads.ADSState(binary.LittleEndian.Uint16(req[0:2]))

	s.mu.Lock()
	var err ads.ErrorCode
	if state < ads.STATE_MAXSTATES {
		s.state = state
		err = ads.NoError
	} else {
		err = ads.DeviceInvalidSize
	}
	s.mu.Unlock()

	return buildWriteControlResponse(header, err)
}

/* ===================== DEVICE NOTIFICATIONS ===================== */

// handleAddDeviceNotification implements the server side of ADS Add Device
// Notification (command 0x0006).
//
// Request layout (official ADS documentation):
//
//	Index Group      4 bytes
//	Index Offset     4 bytes
//	Length           4 bytes
//	TransMode        4 bytes   (ADSTRANSMODE)
//	Max Delay        4 bytes   (100ns ticks; advisory)
//	Cycle Time       4 bytes   (100ns ticks; SERVERCYCLE only)
//	reserved        16 bytes   (must be zero; not enforced)
//
// The response carries the result code and the notification handle. Samples
// are read back through OnRead and pushed to the registering client's AMS
// source address. SERVERONCHA fires when the monitored data changes (checked
// after every successful write to it); SERVERCYCLE fires every cycle time.
func (s *Server) handleAddDeviceNotification(header *ams.Header, req []byte) []byte {
	if len(req) < 24 {
		return buildAddNotificationResponse(header, ads.DeviceInvalidSize, 0)
	}

	group := binary.LittleEndian.Uint32(req[0:4])
	offset := binary.LittleEndian.Uint32(req[4:8])
	length := binary.LittleEndian.Uint32(req[8:12])
	transMode := ads.AdsTransMode(binary.LittleEndian.Uint32(req[12:16]))
	// Max delay (req[16:20]) and cycle time (req[20:24]) are 100-nanosecond
	// ticks on the wire — the official client marshals its millisecond
	// settings as value * 10000 — so convert to milliseconds here.
	cycleMS := binary.LittleEndian.Uint32(req[20:24]) / 10000

	n, code := s.registerNotification(header, nil, group, offset, length, transMode, cycleMS)
	if code != ads.NoError {
		return buildAddNotificationResponse(header, code, 0)
	}
	return buildAddNotificationResponse(header, ads.NoError, n.handle)
}

// registerNotification validates and registers a device notification on the
// raw address (group, offset) for the requester described by header, then
// establishes the on-change baseline (or starts the cycle push) and logs the
// registration. sym, when non-nil, attaches the symbol of a symbol-handle
// registration (ADSIGRP_SYM_VALBYHND) so sample reads go through the symbol
// callbacks with a fallback to the raw OnRead. It returns the registered
// notification and the result code the AddDeviceNotification response
// carries; the caller builds the response frame from it.
func (s *Server) registerNotification(header *ams.Header, sym *Symbol, group, offset, length uint32, transMode ads.AdsTransMode, cycleMS uint32) (*deviceNotification, ads.ErrorCode) {
	if length == 0 {
		return nil, ads.DeviceInvalidSize
	}
	if length > ams.MaxPacketSize {
		// Official code for an oversized notification: "notification size
		// too large" (ADSERR_DEVICE_INVALIDWATCHSIZE).
		return nil, ads.DeviceInvalidWatchsize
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

	// On-change mode: snapshot the current value as the baseline without
	// sending anything, so the first push happens on the first real change.
	// For symbol registrations this reads through the symbol callback (if
	// set), so the baseline reflects what the pushes will carry.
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

// handleDeleteDeviceNotification implements the server side of ADS Delete
// Device Notification (command 0x0007): the request carries the notification
// handle, the response only a result code.
func (s *Server) handleDeleteDeviceNotification(header *ams.Header, req []byte) []byte {
	if len(req) < 4 {
		return buildDeleteNotificationResponse(header, ads.DeviceInvalidSize)
	}
	handle := binary.LittleEndian.Uint32(req[0:4])

	if !s.deleteNotification(handle) {
		// Official code for a stale or unknown notification handle:
		// "notification handle is invalid" (ADSERR_DEVICE_NOTIFYHNDINVALID).
		return buildDeleteNotificationResponse(header, ads.DeviceNotifyHandleInvalid)
	}

	s.log.Info("Device notification deleted", "handle", handle)
	return buildDeleteNotificationResponse(header, ads.NoError)
}

// deleteNotification removes the notification with the given handle, if it
// still exists, and tears its state down (ticker, pending state). It returns
// whether the notification existed; used by the delete command and by
// internal teardown (e.g. when a symbol handle a notification was registered
// on is released).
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

// handleRouterNote processes a router note (AmsTcpCmdRouterNote) received
// on the server's router connection. The Go router announces peer
// disconnects this way (ams.RouterNotePeerClosed): the OnClientDisconnect
// hook fires, and the notifications registered by the disconnecting
// endpoint are reaped — without that they would push samples to a dead
// address forever. Unknown note types are logged and dropped.
func (s *Server) handleRouterNote(payload []byte) {
	netId, port, ok := ams.ParseRouterNotePeerClosed(payload)
	if !ok {
		s.log.Warn("unknown router note", "len", len(payload))
		return
	}

	s.log.Info("Client disconnected", "netid", netId, "port", port)

	// Reap before the hook fires: when user code runs, the orphaned
	// notifications are already gone, so a request arriving in parallel
	// cannot push samples to the dead address in between.
	s.reapNotificationsFor(netId, port)

	// The hook runs outside the server lock: user code may block, and
	// the lock would serialize it against every request.
	s.mu.RLock()
	hook := s.OnClientDisconnect
	s.mu.RUnlock()
	if hook != nil {
		hook(netId, port)
	}
}

// reapNotificationsFor tears down the device notifications registered by
// the endpoint identified by netId and port — the registrations of a
// disconnecting client, which would otherwise keep pushing samples (and
// burning cycle tickers) towards a dead AMS address.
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
// given index group/offset. Call it when the server's own data changes — for
// example a background task updating a process image — so subscribers receive
// a push; writes from clients already fire this automatically. It mirrors the
// valueChanged-driven notification pushes of the C# AdsSymbolicServerSample.
// Notifications in SERVERCYCLE mode are unaffected: their ticker keeps
// pushing regardless.
func (s *Server) NotifyChange(indexGroup, indexOffset uint32) {
	s.checkNotifications(indexGroup, indexOffset)
}

// checkNotifications fires all on-change notifications monitoring the given
// index group/offset: it reads the current sample through OnRead and pushes
// it when it differs from the last sample sent.
func (s *Server) checkNotifications(group, offset uint32) {
	// Fast path: most servers run without any device notification, and
	// checkNotifications sits on the write hot path. The atomic count keeps
	// the notification lock off that path entirely while none is registered.
	if s.notifCount.Load() == 0 {
		return
	}

	type pending struct {
		n    *deviceNotification
		data []byte // push-dedicated sample copy, recycled after the push
	}

	// A check normally matches zero or one notification; the stack-backed
	// slice keeps that case allocation-free. More matches than the stack
	// holds fall back to a heap slice through append.
	var stack [8]pending
	toPush := stack[:0]

	s.notifMu.Lock()
	for _, n := range s.notifs {
		if n.transMode != ads.AdsTransServerOnCha || n.group != group || n.offset != offset {
			continue
		}
		buf, code := s.readSample(n)
		if code != ads.NoError {
			// readSample recycles the buffer itself on error and
			// returns nil, so there is nothing to release here.
			continue
		}
		if n.hasBaseline && bytes.Equal(n.baseline, buf) {
			ams.PutBuffer(buf) // unchanged: recycle the sample right away
			continue
		}

		// Changed. The push gets a dedicated copy of the sample so the
		// baseline can be recycled by a later change while this push is
		// still in flight; the old baseline is referenced only by the
		// baseline slot (under this lock), so recycling it here is safe.
		push := ams.GetBuffer(len(buf))
		copy(push, buf)
		if n.baseline != nil {
			ams.PutBuffer(n.baseline)
		}
		n.baseline = buf
		n.hasBaseline = true
		toPush = append(toPush, pending{n: n, data: push})
	}
	s.notifMu.Unlock()

	for _, p := range toPush {
		s.pushNotification(p.n, p.data)
		ams.PutBuffer(p.data)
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
				// Cycle notifications keep no baseline: the push copied
				// the sample into its frame, so recycle the buffer.
				ams.PutBuffer(buf)
			}
		}
	}()
}

// readSample reads n.length bytes of the monitored data. OnRead runs under
// s.mu.RLock, like the regular read path, so it is serialized against
// concurrent OnWrite callbacks. The symRead hook (if set) is consulted
// first, for synthetic index groups no data callback backs; symbol-handle
// registrations (n.sym set) then go through the symNotifRead hook (the
// symbol callback), falling back to OnRead at the symbol's address.
//
// The sample comes from the ams buffer pool; on success the caller owns the
// returned buffer and must either retain it (as the notification baseline)
// or recycle it with ams.PutBuffer. On error the buffer is recycled here
// and nil is returned.
func (s *Server) readSample(n *deviceNotification) ([]byte, ads.ErrorCode) {
	buf := ams.GetBuffer(int(n.length))

	s.mu.RLock()
	var err ads.ErrorCode
	handled := false
	if s.symRead != nil {
		if code, ok := s.symRead(n.group, n.offset, buf); ok {
			err, handled = code, true
		}
	}
	// Symbol-handle registrations read through the symbol callback when it
	// is set; a declining hook (or a raw registration) falls through to
	// OnRead at the symbol's address.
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
		ams.PutBuffer(buf)
		return nil, err
	}
	return buf, ads.NoError
}

// pushNotification sends one sample to the client that registered the
// notification, as an official ADS Device Notification (command 0x0008)
// carrying an AdsNotificationStream — the stamp-batch wire format the TwinCAT
// runtime and the official C# client use (see ads.BuildNotificationStream):
//
//	Length     4 bytes   size of everything after this field
//	Stamps     4 bytes   1
//	TimeStamp  8 bytes   Windows FILETIME (100ns since 1601-01-01)
//	Samples    4 bytes   1
//	Handle     4 bytes   notification handle
//	Size       4 bytes   sample size
//	data       n bytes
//
// A failed push (the client's route vanished, e.g. it disconnected) removes
// the notification so it cannot leak.
func (s *Server) pushNotification(n *deviceNotification, data []byte) {
	s.notifMu.Lock()
	_, stillRegistered := s.notifs[n.handle]
	s.notifMu.Unlock()
	if !stillRegistered {
		return
	}

	// Snapshot the connection under s.mu: Stop may nil it concurrently.
	// Pushing on an already closed connection just fails below, which
	// deletes the notification.
	s.mu.RLock()
	conn := s.conn
	s.mu.RUnlock()
	if conn == nil {
		return
	}

	// One pooled buffer carries the whole frame: [TCP header][AMS header]
	// [notification stream]. The stream is built straight into the payload
	// area — no intermediate allocation. Notifications travel as requests
	// (state flags 0x0004): the official client dispatches command 8 only
	// from its request path and silently drops response-flagged frames.
	// InvokeID stays 0; clients dispatch it by its command ID.
	streamLen := ads.NotificationStreamSize(len(data))
	out := ams.GetBuffer(ams.TcpHeaderSize + ams.HeaderSize + streamLen)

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
	ams.PutBuffer(out)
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

// filetimeNow returns the current time as a Windows FILETIME: the number of
// 100-nanosecond intervals since 1601-01-01 UTC, the timestamp format of the
// official AdsNotificationHeader.
func filetimeNow() uint64 {
	const windowsToUnix = 116444736000000000 // 100ns ticks between 1601 and 1970
	return uint64(time.Now().UnixNano()/100) + windowsToUnix
}
