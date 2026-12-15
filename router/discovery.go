package router

import (
	"net"
	"os"

	"github.com/PeterZerlauth/beckhoff/adsutility"
)

// discoveryLoop answers AMS/UDP discovery requests on pc. Only ServerInfo
// requests are answered (with the router's NetId); the route-management
// services (AddRoute, DeleteRoute, ReadRoutes) are not implemented — this
// router's routes come from its configuration, not from discovery — and
// are ignored. The loop ends when Stop closes pc.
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

		req, err := adsutility.Unmarshal(buf[:n])
		if err != nil {
			r.log.Warn("UDP discovery: bad request", "from", from, "error", err)
			continue
		}
		if req.Response || req.ServiceID != adsutility.ServiceServerInfo {
			continue
		}

		data, err := adsutility.Marshal(r.discoveryResponse(req))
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
func (r *Router) discoveryResponse(req *adsutility.Message) *adsutility.Message {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}
	return &adsutility.Message{
		InvokeID:  req.InvokeID,
		ServiceID: adsutility.ServiceServerInfo,
		Response:  true,
		Address: adsutility.Address{
			NetID: r.localNetId,
			Port:  r.tcpPort,
		},
		Tags: []adsutility.Tag{
			adsutility.ResultTag(0),
			adsutility.NetIDTag(r.localNetId),
			adsutility.StringTag(adsutility.TagComputerName, hostname),
			adsutility.StringTag(adsutility.TagDescription, "beckhoff go router"),
		},
	}
}
