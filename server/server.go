package server

import (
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

func NewServer(port uint16, name string) *Server {
	log := logger.GetLogger("", 7).Log()

	s := &Server{
		name:   name,
		state:  ads.STATE_RUN,
		log:    log,
		notifs: make(map[uint32]*deviceNotification),
	}

	s.conn = ams.NewConnection(port, s, s.log)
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

// SetRouterAddress overrides the router endpoint (host:port) this server
// connects to. Must be called before Start.
func (s *Server) SetRouterAddress(addr string) {
	s.conn.SetRouterAddress(addr)
}

// SetState sets the ADS state reported to ReadState requests; the default is
// ads.STATE_RUN. Invalid states are ignored. State-change notifications
// registered on IndexGroupDeviceData fire when the state changes.
func (s *Server) SetState(state ads.ADSState) {
	if state >= ads.STATE_MAXSTATES {
		return
	}
	s.mu.Lock()
	s.state = state
	s.mu.Unlock()
	s.checkNotifications(uint32(ads.IndexGroupDeviceData), 0)
}

// SetDeviceState sets the device state word reported alongside the ADS state;
// the default is 0. Its meaning is device-specific. State-change
// notifications registered on IndexGroupDeviceData fire when it changes.
func (s *Server) SetDeviceState(deviceState uint16) {
	s.mu.Lock()
	s.deviceState = deviceState
	s.mu.Unlock()
	s.checkNotifications(uint32(ads.IndexGroupDeviceData), 0)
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
		allocator.Default.Free(n.baseline)
		n.baseline = nil
	}
	s.notifCount.Add(-1)
}

// filetimeNow returns the current time as a Windows FILETIME: 100ns ticks
// since 1601-01-01 UTC.
func filetimeNow() uint64 {
	const windowsToUnix = 116444736000000000 // 100ns ticks between 1601 and 1970
	return uint64(time.Now().UnixNano()/100) + windowsToUnix
}
