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

