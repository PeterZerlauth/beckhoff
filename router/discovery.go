package router

import (
	"errors"
	"net"
	"os"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// Result codes for route-management responses. The discovery protocol
// carries a 32-bit Result tag; the official managed router does not answer
// these services (specifications/undocumented_specs.md §2.1), so every code except
// resultOK is implementation-defined for this router.
const (
	resultOK int32 = iota
	resultInvalidRequest
	resultRouteExists
	resultRouteNotFound
	resultRouterStopping
	resultInternal
)

// discoveryLoop answers AMS/UDP discovery requests on pc. ServerInfo
// requests are answered with the router's NetId; the route-management
// services (AddRoute, DeleteRoute, ReadRoutes) manage the live route
// table and persist changes to the config file. Requests for unknown
// services stay unanswered. The loop ends when Stop closes pc.
func (r *Router) discoveryLoop(pc net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			select {
			case <-r.stop:
				return
			default:
			}
			r.log.Warn("UDP discovery read error", "error", err)
			return
		}

		req, err := discoUnmarshal(buf[:n])
		if err != nil {
			r.log.Warn("UDP discovery: bad request", "from", from, "error", err)
			continue
		}
		if req.Response {
			continue
		}

		var resp *discoMessage
		switch req.ServiceID {
		case svcServerInfo:
			resp = r.discoveryResponse(req)
		case svcAddRoute:
			resp = r.handleAddRoute(req)
		case svcDeleteRoute:
			resp = r.handleDeleteRoute(req)
		case svcReadRoutes:
			resp = r.handleReadRoutes(req)
		default:
			continue // unknown service: stay silent, as before
		}

		data, err := discoMarshal(resp)
		if err != nil {
			r.log.Warn("UDP discovery: bad response", "error", err)
			continue
		}
		if _, err := pc.WriteTo(data, from); err != nil {
			r.log.Warn("UDP discovery: write failed", "from", from, "error", err)
		}
	}
}

// discoveryResponse builds the ServerInfo answer: result 0, the router's
// NetId, the host name and a description; the address field carries the
// router endpoint (NetId + TCP router port). The TwinCAT version tag is
// deliberately absent — this is not a TwinCAT runtime.
func (r *Router) discoveryResponse(req *discoMessage) *discoMessage {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}
	return &discoMessage{
		InvokeID:  req.InvokeID,
		ServiceID: svcServerInfo,
		Response:  true,
		Address: discoAddress{
			NetID: r.localNetId,
			Port:  r.tcpPort,
		},
		Tags: []discoTag{
			discoResultTag(0),
			discoNetIDTag(r.localNetId),
			discoStringTag(tagComputerName, hostname),
			discoStringTag(tagDescription, "beckhoff go router"),
		},
	}
}

/* ===================== ROUTE MANAGEMENT ===================== */

// handleAddRoute adds a remote route from an AddRoute request: the NetId
// tag (7) identifies the peer, the IPAddress tag (8) carries its address
// (4 or 16 raw bytes) and RouteName (12) is its label, defaulting to the
// NetId string. The route joins the live table and is persisted to the
// config file; a persistence failure rolls the route back so the live
// table and the file stay consistent.
func (r *Router) handleAddRoute(req *discoMessage) *discoMessage {
	netid, ok := req.netID()
	if !ok || netid == (ams.NetId{}) {
		return r.routeResponse(req, svcAddRoute, resultInvalidRequest)
	}
	ipTag, ok := req.tag(tagIPAddress)
	if !ok || (len(ipTag.Value) != net.IPv4len && len(ipTag.Value) != net.IPv6len) {
		return r.routeResponse(req, svcAddRoute, resultInvalidRequest)
	}
	name, _ := req.stringTag(tagRouteName)
	if name == "" {
		name = netid.String()
	}
	rc := RemoteConnection{
		Name:    name,
		Address: net.IP(ipTag.Value).String(),
		NetId:   netid.String(),
		Type:    "TCP_IP",
	}

	r.mu.Lock()
	err := r.addRemoteRouteLocked(netid, rc)
	r.mu.Unlock()
	if err != nil {
		return r.routeResponse(req, svcAddRoute, routeResultCode(err))
	}

	r.log.Info("Route added", "netid", netid, "name", rc.Name, "address", rc.Address)
	if err := r.persistRoutes(); err != nil {
		r.log.Error("Route persistence failed; rolling back", "netid", netid, "error", err)
		r.rollbackRemoteRoute(netid)
		return r.routeResponse(req, svcAddRoute, resultInternal)
	}
	return r.routeResponse(req, svcAddRoute, resultOK)
}

// handleDeleteRoute removes a remote route. The NetId tag (7) identifies
// the route directly; a RouteName tag (12) alone matches a configured
// route name. The route leaves the live table, its live link is closed
// and the change is persisted; a persistence failure re-adds the route so
// the live table and the file stay consistent.
func (r *Router) handleDeleteRoute(req *discoMessage) *discoMessage {
	netid, hasNetID := req.netID()
	name, hasName := req.stringTag(tagRouteName)
	if !hasNetID && !hasName {
		return r.routeResponse(req, svcDeleteRoute, resultInvalidRequest)
	}

	var id ams.NetId
	if hasNetID && netid != (ams.NetId{}) {
		id = netid
	} else {
		found := false
		r.mu.RLock()
		for _, oid := range r.remoteOrder {
			if r.remoteCfg[oid].Name == name {
				id, found = oid, true
				break
			}
		}
		r.mu.RUnlock()
		if !found {
			return r.routeResponse(req, svcDeleteRoute, resultRouteNotFound)
		}
	}

	r.mu.Lock()
	rc, live, err := r.deleteRemoteRouteLocked(id)
	r.mu.Unlock()
	if err != nil {
		return r.routeResponse(req, svcDeleteRoute, routeResultCode(err))
	}

	if live != nil {
		_ = live.conn.Close()
	}
	r.log.Info("Route deleted", "netid", id, "name", rc.Name)

	if err := r.persistRoutes(); err != nil {
		r.log.Error("Route persistence failed; restoring route", "netid", id, "error", err)
		r.readdRemoteRoute(id, rc)
		return r.routeResponse(req, svcDeleteRoute, resultInternal)
	}
	return r.routeResponse(req, svcDeleteRoute, resultOK)
}

// handleReadRoutes lists the configured remote routes: for each route a
// NetId tag (7), an IPAddress tag (8, raw address bytes) and a RouteName
// tag (12), preceded by a result tag. Routes whose address is not an IP
// literal omit the IPAddress tag.
func (r *Router) handleReadRoutes(req *discoMessage) *discoMessage {
	r.mu.RLock()
	tags := make([]discoTag, 0, 1+3*len(r.remoteOrder))
	tags = append(tags, discoResultTag(resultOK))
	for _, id := range r.remoteOrder {
		rc := r.remoteCfg[id]
		tags = append(tags, discoNetIDTag(id))
		if ip := remoteAddressIP(rc.Address); ip != nil {
			value := []byte(ip.To16())
			if v4 := ip.To4(); v4 != nil {
				value = v4
			}
			tags = append(tags, discoTag{ID: tagIPAddress, Value: value})
		}
		tags = append(tags, discoStringTag(tagRouteName, rc.Name))
	}
	r.mu.RUnlock()

	return &discoMessage{
		InvokeID:  req.InvokeID,
		ServiceID: svcReadRoutes,
		Response:  true,
		Address:   discoAddress{NetID: r.localNetId, Port: r.tcpPort},
		Tags:      tags,
	}
}

// routeResponse builds a route-management answer carrying a result code;
// the address field carries the router endpoint, as in ServerInfo.
func (r *Router) routeResponse(req *discoMessage, svc discoServiceID, code int32) *discoMessage {
	return &discoMessage{
		InvokeID:  req.InvokeID,
		ServiceID: svc,
		Response:  true,
		Address:   discoAddress{NetID: r.localNetId, Port: r.tcpPort},
		Tags:      []discoTag{discoResultTag(code)},
	}
}

// routeResultCode maps a route-management sentinel error to its response
// code.
func routeResultCode(err error) int32 {
	switch {
	case errors.Is(err, errRouteExists):
		return resultRouteExists
	case errors.Is(err, errRouteNotFound):
		return resultRouteNotFound
	case errors.Is(err, errRouterStopping):
		return resultRouterStopping
	default:
		return resultInternal
	}
}

// rollbackRemoteRoute removes a just-added route after a persistence
// failure, leaving the live table matching the config file; a link that
// came up in the meantime is closed.
func (r *Router) rollbackRemoteRoute(id ams.NetId) {
	r.mu.Lock()
	_, live, err := r.deleteRemoteRouteLocked(id)
	r.mu.Unlock()
	if err != nil {
		r.log.Warn("Route rollback failed", "netid", id, "error", err)
		return
	}
	if live != nil {
		_ = live.conn.Close()
	}
}

// readdRemoteRoute restores a deleted route after a persistence failure;
// the restarted connect loop re-dials the link closed during the delete.
func (r *Router) readdRemoteRoute(id ams.NetId, rc RemoteConnection) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.addRemoteRouteLocked(id, rc); err != nil {
		r.log.Warn("Route restore failed", "netid", id, "error", err)
	}
}

// remoteAddressIP parses the IP literal of a configured remote address (a
// bare IP or a host:port pair); it returns nil for hostnames.
func remoteAddressIP(address string) net.IP {
	if ip := net.ParseIP(address); ip != nil {
		return ip
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}
