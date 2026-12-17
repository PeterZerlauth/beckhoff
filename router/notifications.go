package router

import (
	"encoding/binary"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// Device-notification tracking (specifications/router_specs.md §4.4). The
// router forwards notification traffic unchanged but watches the Add/Remove
// DeviceNotification commands that pass through it, so that a client which
// disconnects without deleting its registrations does not leave the server
// pushing to a dead route — and a new client that reuses the freed port does
// not receive the old client's samples.
//
// The router learns a handle from the AddDeviceNotification response (the only
// place the server's handle appears on the wire) and remembers it against the
// subscribing client. On disconnect it sends a DeleteDeviceNotification to
// each server for every handle still held, and reserves the client's port for
// a short cleanup window so the port cannot be reassigned while the servers
// tear the registrations down.

// clientNotif identifies one device notification a client holds at a server:
// the server-assigned handle plus the address of the server that issued it.
// It is the key of Client.notifs and the unit the router deletes on disconnect.
type clientNotif struct {
	handle uint32
	netId  ams.NetId
	port   uint16
}

// notifPortHoldTimeout is how long a disconnected client's port stays out of
// the dynamic assignment pool after its notification cleanup, so a new client
// cannot reuse it and receive the old client's stale notifications. A
// package-level variable so tests can shorten it.
var notifPortHoldTimeout = 2 * time.Second

// trackNotifFrame inspects one AMS frame passing through the router (body is
// the AMS header plus payload) and updates the notification tables. It is a
// no-op for every command other than Add/DeleteDeviceNotification, so the
// forwarding hot path pays only two field reads.
//
// A successful AddDeviceNotification response carries the server-assigned
// handle; the router records it against the subscribing client (addressed by
// the frame target). A DeleteDeviceNotification request tells the router the
// client dropped a registration itself; the router forgets it so the
// disconnect cleanup does not send a redundant delete.
func (r *Router) trackNotifFrame(arrived *Client, body []byte) {
	if len(body) < ams.HeaderSize {
		return
	}
	commandID := binary.LittleEndian.Uint16(body[16:18])
	stateFlags := binary.LittleEndian.Uint16(body[18:20])

	switch commandID {
	case ads.CmdAddNotification:
		// Response layout: [result][handle].
		if stateFlags != ams.AmsStateResponse || len(body) < ams.HeaderSize+8 {
			return
		}
		if result := binary.LittleEndian.Uint32(body[ams.HeaderSize:]); result != 0 {
			return
		}
		handle := binary.LittleEndian.Uint32(body[ams.HeaderSize+4:])
		if handle == 0 {
			return
		}
		r.recordClientNotif(
			ams.NetId(body[0:6]), binary.LittleEndian.Uint16(body[6:8]),
			clientNotif{
				handle: handle,
				netId:  ams.NetId(body[8:14]),
				port:   binary.LittleEndian.Uint16(body[14:16]),
			})

	case ads.CmdDeleteNotification:
		// Request layout: [handle]. The deleting client is the connection
		// the frame arrived on; the server is the frame target.
		if stateFlags != ams.AmsStateRequest || len(body) < ams.HeaderSize+4 {
			return
		}
		arrived.dropClientNotif(clientNotif{
			handle: binary.LittleEndian.Uint32(body[ams.HeaderSize:]),
			netId:  ams.NetId(body[0:6]),
			port:   binary.LittleEndian.Uint16(body[6:8]),
		})
	}
}

// recordClientNotif records a notification handle on the local client
// registered at the given address. The route lock is released before the
// client's notification lock is taken, so the two never nest.
func (r *Router) recordClientNotif(clientNetId ams.NetId, clientPort uint16, n clientNotif) {
	r.mu.RLock()
	entry, ok := r.routes[routeKey{netId: clientNetId, port: clientPort}]
	r.mu.RUnlock()
	if !ok || entry.client == nil {
		return
	}
	entry.client.addClientNotif(n)
}

// addClientNotif records one notification handle. It runs from the server's
// connection goroutine, while the disconnect cleanup runs from the client's
// own goroutine, so notifMu serializes the two.
func (c *Client) addClientNotif(n clientNotif) {
	c.notifMu.Lock()
	if c.notifs == nil {
		c.notifs = make(map[clientNotif]struct{})
	}
	c.notifs[n] = struct{}{}
	c.notifMu.Unlock()
}

// dropClientNotif forgets one notification handle after the client deleted the
// registration itself.
func (c *Client) dropClientNotif(n clientNotif) {
	c.notifMu.Lock()
	delete(c.notifs, n)
	c.notifMu.Unlock()
}

// snapshotClientNotifs returns the notification handles the client still holds.
func (c *Client) snapshotClientNotifs() []clientNotif {
	c.notifMu.Lock()
	out := make([]clientNotif, 0, len(c.notifs))
	for n := range c.notifs {
		out = append(out, n)
	}
	c.notifMu.Unlock()
	return out
}

// cleanupClientNotifications runs when a client disconnects (§4.4): it sends a
// DeleteDeviceNotification to every server the client still holds a handle
// with, so the servers stop pushing to the dead route, and reserves the
// client's port for the cleanup window. Clients without tracked registrations
// skip both steps — there is nothing that can go stale.
func (r *Router) cleanupClientNotifications(c *Client) {
	if c.netId == (ams.NetId{}) || c.port == 0 {
		return
	}
	notifs := c.snapshotClientNotifs()
	if len(notifs) == 0 {
		return
	}

	select {
	case <-r.stop:
		// The router is shutting down; the servers will fail their pushes
		// to the dead route and tear the registrations down themselves.
		return
	default:
	}

	src := ams.Address{NetId: c.netId, Port: c.port}
	for _, n := range notifs {
		frame := r.buildDeleteNotification(src, ams.Address{NetId: n.netId, Port: n.port}, n.handle)
		if err := r.Forward(n.netId, n.port, frame); err != nil {
			r.log.Warn("Notification cleanup: delete failed",
				"handle", n.handle, "server", n.netId, "port", n.port, "error", err)
		}
		allocator.Default.Free(frame)
	}

	r.reservePort(routeKey{netId: c.netId, port: c.port}, time.Now().Add(notifPortHoldTimeout))
	r.log.Info("Notification cleanup sent",
		"client", c.netId, "port", c.port, "handles", len(notifs))
}

// buildDeleteNotification assembles a DeleteDeviceNotification (0x0007)
// request frame: the AMS/TCP header, an AMS header addressed to the server
// with the disconnecting client as source, and the handle as payload. The
// router sends it on the client's behalf; the server's response is addressed
// to the now-dead client route and drops. The returned frame is pooled and
// must be recycled with allocator.Default.Free.
func (r *Router) buildDeleteNotification(src, dst ams.Address, handle uint32) []byte {
	out := allocator.Default.Allocate(ams.TcpHeaderSize + ams.HeaderSize + 4)
	binary.LittleEndian.PutUint16(out[0:2], ams.AmsTcpCmdPacket)
	binary.LittleEndian.PutUint32(out[2:6], uint32(ams.HeaderSize+4))

	var hdr ams.Header
	hdr.TargetNetId = dst.NetId
	hdr.TargetPort = dst.Port
	hdr.SourceNetId = src.NetId
	hdr.SourcePort = src.Port
	hdr.CommandID = ads.CmdDeleteNotification
	hdr.StateFlags = ams.AmsStateRequest
	hdr.DataLength = 4
	hdr.InvokeID = r.deleteInvokeID.Add(1)
	hdr.EncodeTo(out[ams.TcpHeaderSize:])

	binary.LittleEndian.PutUint32(out[ams.TcpHeaderSize+ams.HeaderSize:], handle)
	return out
}

// reservePort keeps a port out of the dynamic assignment pool until, so a new
// client cannot reuse it while stale notifications are being cleaned up
// (§4.4). Expired reservations are ignored by assignPortLocked, which also
// prunes them lazily.
func (r *Router) reservePort(key routeKey, until time.Time) {
	r.mu.Lock()
	r.reservedPorts[key] = until
	r.mu.Unlock()
}
