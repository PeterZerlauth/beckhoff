package adsutility

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// defaultDiscoverTimeout bounds a search that gets no answer.
const defaultDiscoverTimeout = 2 * time.Second

// invokeSeq numbers the discovery requests so responses can be matched.
var invokeSeq atomic.Int32

// Info describes a discovered router or target.
type Info struct {
	NetID        ams.NetId
	Address      string // source IP of the response
	ComputerName string
	Description  string
	Message      *Message // the full response, for advanced consumers
}

// Options configures a discovery search.
type Options struct {
	// Address is the discovery endpoint as host:port; empty means the
	// IPv4 broadcast address (255.255.255.255) on Port.
	Address string
	// Port is the discovery UDP port used when Address is empty
	// (the standard Port = 48899).
	Port int
	// Timeout bounds the search; zero or less selects the default (2s).
	Timeout time.Duration
}

// Discover sends a ServerInfo request and collects responses until the
// timeout expires. It returns the discovered targets, deduplicated by
// NetId and sorted by NetId string; an empty result with a nil error
// means nothing answered in time. A canceled context aborts the search.
func Discover(ctx context.Context, opts Options) ([]Info, error) {
	dst := opts.Address
	if dst == "" {
		port := opts.Port
		if port <= 0 {
			port = Port
		}
		dst = net.JoinHostPort("255.255.255.255", strconv.Itoa(port))
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultDiscoverTimeout
	}

	remote, err := net.ResolveUDPAddr("udp4", dst)
	if err != nil {
		return nil, err
	}
	pc, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		return nil, err
	}
	defer pc.Close()

	// Closing the socket unblocks a pending read when the context dies;
	// the read error path then reports the context error.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = pc.Close()
		case <-done:
		}
	}()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	req := &Message{
		InvokeID:  invokeSeq.Add(1),
		ServiceID: ServiceServerInfo,
	}
	data, err := Marshal(req)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := pc.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := pc.WriteTo(data, remote); err != nil {
		return nil, err
	}

	var infos []Info
	seen := map[ams.NetId]bool{}
	buf := make([]byte, 4096)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				break // out of time — return what came in
			}
			return nil, err
		}
		info, ok := infoFrom(buf[:n], from)
		if !ok || seen[info.NetID] {
			continue
		}
		seen[info.NetID] = true
		infos = append(infos, info)
	}

	sort.Slice(infos, func(i, j int) bool {
		return infos[i].NetID.String() < infos[j].NetID.String()
	})
	return infos, nil
}

// infoFrom turns a discovery response into an Info; responses that are
// not ServerInfo answers or carry no NetId tag are skipped.
func infoFrom(data []byte, from net.Addr) (Info, bool) {
	m, err := Unmarshal(data)
	if err != nil || !m.Response || m.ServiceID != ServiceServerInfo {
		return Info{}, false
	}
	netID, ok := m.NetID()
	if !ok {
		return Info{}, false
	}
	info := Info{
		NetID:   netID,
		Address: hostOf(from),
		Message: m,
	}
	info.ComputerName, _ = m.StringTag(TagComputerName)
	info.Description, _ = m.StringTag(TagDescription)
	return info, true
}

// hostOf extracts the IP part of a UDP address.
func hostOf(addr net.Addr) string {
	if udp, ok := addr.(*net.UDPAddr); ok {
		return udp.IP.String()
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}
