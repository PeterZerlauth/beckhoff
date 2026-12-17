package router

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/logger"
)

// routeKey identifies a local route by AMS NetId and port.
type routeKey struct {
	netId ams.NetId
	port  uint16
}

// RouteEntry is one registered local route: the connection serving it plus
// its registration metadata. Per-route state that must outlive a single
// lookup belongs here rather than on Client or in the map key.
type RouteEntry struct {
	client *Client

	// registeredAt is when the route was registered.
	registeredAt time.Time

	// requestedPort is the port the client asked for; AmsPortUnfixed (0)
	// means the router assigned the dynamic port recorded in the map key.
	requestedPort uint16
}

type Router struct {
	mu sync.RWMutex

	localNetId ams.NetId

	routes  map[routeKey]*RouteEntry // local devices, by NetId + port
	remotes map[ams.NetId]*Client    // remote routers, by NetId only
	clients map[*Client]struct{}

	// reservedPorts holds the ports of clients that disconnected while
	// holding device notifications, with the time each reservation expires
	// (router_specs.md §4.4). assignPortLocked keeps them out of the dynamic
	// pool so a new client cannot reuse a port whose stale notifications are
	// still being cleaned up. Guarded by mu.
	reservedPorts map[routeKey]time.Time

	// deleteInvokeID supplies invoke IDs for the DeleteDeviceNotification
	// requests the router sends on behalf of disconnecting clients.
	deleteInvokeID atomic.Uint32

	// remoteCfg maps the NetIds of configured TCP_IP remote connections;
	// inbound remote links are adopted only for these NetIds. Guarded by
	// mu: route management (AddRoute/DeleteRoute) mutates it at runtime.
	remoteCfg map[ams.NetId]RemoteConnection

	// remoteOrder lists the configured remote NetIds in configuration
	// order; IP-match adoption resolves ambiguous matches (two remotes
	// sharing one source IP) deterministically. Guarded by mu.
	remoteOrder []ams.NetId

	// remoteStops carries the per-route stop channels of the connectRemote
	// loops; DeleteRoute closes one to end the loop for a removed route.
	// Guarded by mu.
	remoteStops map[ams.NetId]chan struct{}

	// configPath is the settings file Start read; route changes are
	// persisted back to it. Empty for routers started via start(cfg)
	// (tests), which have no file to persist to. Written once in Start
	// before any goroutine that reads it starts; read-only afterwards.
	configPath string

	// persistMu serializes settings.json rewrites so concurrent route
	// changes cannot lose each other's updates.
	persistMu sync.Mutex

	listener net.Listener
	log      *slog.Logger

	// tlsListener is the Secure ADS router-to-router listener on port 8016
	// (router_specs.md §3.8); nil when TLS is not configured. Accepted
	// connections are plain TCP until handleTLSDial wraps them in TLS.
	// tlsServerConfig is the listener-side TLS configuration (presenting
	// tlsCert, fingerprint-verifying the client); tlsCert is the router's
	// self-signed certificate, also used as the client certificate on
	// outbound TLS dials. All are written once in start and read without a
	// lock, like listener.
	tlsListener     net.Listener
	tlsServerConfig *tls.Config
	tlsCert         tls.Certificate

	// tcpPort is the configured TCP router port, echoed in the AMS/UDP
	// discovery response's address field.
	tcpPort uint16

	// discoveryPc is the AMS/UDP discovery responder socket (up only when
	// UdpDiscoveryPort is configured). Nil/unused otherwise. Like the
	// listeners it is written once in start and read without a lock.
	discoveryPc net.PacketConn

	stop chan struct{}
	once sync.Once

	// remoteWg tracks the connectRemote goroutines started in start; Stop
	// waits for them so a caller can observe a quiesced router (and tests
	// can restore package-level seams without racing a live goroutine).
	remoteWg sync.WaitGroup
}

func NewRouter() *Router {
	return &Router{
		routes:        make(map[routeKey]*RouteEntry),
		remotes:       make(map[ams.NetId]*Client),
		clients:       make(map[*Client]struct{}),
		reservedPorts: make(map[routeKey]time.Time),
		remoteCfg:     make(map[ams.NetId]RemoteConnection),
		remoteStops:   make(map[ams.NetId]chan struct{}),
		log:           logger.GetLogger("", 7).Log(),
		stop:          make(chan struct{}),
	}
}

/* ===================== START ===================== */
func (r *Router) Start() error {
	r.configPath = "settings.json"
	cfg, err := LoadConfig(r.configPath)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	return r.start(cfg)
}

// start brings up the listeners and the remote connections from cfg. Start
// reads settings.json and delegates here; tests build a Config directly.
func (r *Router) start(cfg *Config) error {
	netid, err := ams.ParseNetId(cfg.AmsRouter.NetId)
	if err != nil {
		return fmt.Errorf("failed to init router: %w", err)
	}

	r.localNetId = netid
	r.log.Info("Local NetID", "netid", netid)

	// TcpPort: 0 or absent selects the standard router port.
	port := cfg.AmsRouter.TcpPort
	if port <= 0 {
		port = ams.RouterTcpPort
	}

	// ListenAddress is optional; empty binds loopback only.
	addr := cfg.AmsRouter.ListenAddress
	if addr == "" {
		addr = "127.0.0.1"
	}

	ln, err := listenRetry(addr, port)
	if err != nil {
		if errors.Is(err, syscall.Errno(10013)) {
			r.log.Warn("Ads Router disabled: port bind failed")
			return nil
		}
		return fmt.Errorf("failed to start ADS router: %w", err)
	}

	r.listener = ln
	r.tcpPort = uint16(port)
	r.log.Info("ADS Router started", "address", ln.Addr().String())

	// Secure ADS: bring up the router-to-router TLS listener and load the
	// router's certificate when TLS is requested — either the listener itself
	// or any remote dialed over TLS (mTLS needs the client certificate on
	// both sides). A listener whose certificate fails to load is a start
	// error; remote-only TLS dials degrade to a warning. A failure after the
	// plain listener is up closes it again, so a failed start leaves no
	// listener behind (acceptLoop has not started yet, so the field is
	// written without a lock).
	if cfg.AmsRouter.TLSEnabled || anyRemoteTLSEnabled(cfg) {
		cert, certErr := loadTLSKeyPair(cfg.AmsRouter.TLSCertFile, cfg.AmsRouter.TLSKeyFile)
		if certErr != nil && cfg.AmsRouter.TLSEnabled {
			_ = r.listener.Close()
			r.listener = nil
			return fmt.Errorf("failed to start Secure ADS listener: %w", certErr)
		}
		if certErr != nil {
			r.log.Warn("TLS remotes configured but the router certificate failed to load; TLS dials will fail", "error", certErr)
		} else {
			r.tlsCert = cert
			if cfg.AmsRouter.TLSEnabled {
				tlsPort := cfg.AmsRouter.TLSPort
				if tlsPort <= 0 {
					tlsPort = ams.SecureRouterTcpPort
				}
				tlsLn, err := listenRetry(addr, tlsPort)
				if err != nil {
					_ = r.listener.Close()
					r.listener = nil
					return fmt.Errorf("failed to start Secure ADS listener: %w", err)
				}
				r.tlsListener = tlsLn
				r.tlsServerConfig = newServerTLSConfig(cert, r.verifyRemoteFingerprint)
				r.log.Info("Secure ADS listener started", "address", tlsLn.Addr().String())
				go r.tlsAcceptLoop()
			}
		}
	}

	// remoteCfg is the trust anchor for inbound remote links: only
	// configured remote NetIds may adopt a route. Invalid entries are
	// skipped here with a warning.
	r.remoteCfg = make(map[ams.NetId]RemoteConnection, len(cfg.AmsRouter.RemoteConnections))
	r.remoteStops = make(map[ams.NetId]chan struct{}, len(cfg.AmsRouter.RemoteConnections))
	for _, rc := range cfg.AmsRouter.RemoteConnections {
		if rc.Type != "TCP_IP" {
			continue
		}
		id, err := ams.ParseNetId(rc.NetId)
		if err != nil {
			r.log.Warn("Invalid NetID", "netid", rc.NetId)
			continue
		}
		r.mu.Lock()
		err = r.addRemoteRouteLocked(id, rc)
		r.mu.Unlock()
		if err != nil {
			r.log.Warn("Remote route not started", "netid", rc.NetId, "error", err)
		}
	}

	// AMS/UDP discovery responder: up only when UdpDiscoveryPort is set.
	// A bind failure warns and leaves the router running — discovery is an
	// auxiliary service, not a requirement.
	if cfg.AmsRouter.UdpDiscoveryPort > 0 {
		pc, err := net.ListenPacket("udp4", net.JoinHostPort(addr, strconv.Itoa(cfg.AmsRouter.UdpDiscoveryPort)))
		if err != nil {
			r.log.Warn("AMS UDP discovery disabled: bind failed", "error", err)
		} else {
			r.discoveryPc = pc
			r.log.Info("AMS UDP discovery started", "address", pc.LocalAddr().String())
			go r.discoveryLoop(pc)
		}
	}

	go r.acceptLoop()

	return nil
}

// bindRetryWindow bounds how long start retries the listener bind while the
// port is held — an orphaned process from a previous run or a socket
// lingering in TIME_WAIT must not fail the start outright. A variable so
// tests can shorten it.
var bindRetryWindow = 10 * time.Second

// listenRetry binds addr:port, retrying briefly on EADDRINUSE. Other bind
// errors (including the Windows "disabled" errno handled by the caller) are
// returned immediately.
func listenRetry(addr string, port int) (net.Listener, error) {
	deadline := time.Now().Add(bindRetryWindow)
	for {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", addr, port))
		if err == nil {
			return ln, nil
		}
		var errno syscall.Errno
		if !errors.As(err, &errno) || errno != syscall.EADDRINUSE || !time.Now().Before(deadline) {
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

/* ===================== STOP ===================== */
func (r *Router) Stop() {
	r.once.Do(func() {
		r.log.Info("Ads router stop")

		// Closing the stop channel under mu serializes it against the
		// route-management handlers: a handler either sees the closed
		// channel and refuses, or has registered its connect loop (and
		// bumped remoteWg) before the close, which the wait below then
		// observes. Without this, an AddRoute racing Stop could call
		// remoteWg.Add concurrently with Wait.
		r.mu.Lock()
		close(r.stop)
		r.mu.Unlock()

		// Closing the listener unblocks acceptLoop, which then returns via
		// the stop channel. The field stays non-nil on purpose: acceptLoop
		// reads it without a lock, so writing would race.
		if r.listener != nil {
			_ = r.listener.Close()
		}
		if r.tlsListener != nil {
			_ = r.tlsListener.Close()
		}
		if r.discoveryPc != nil {
			_ = r.discoveryPc.Close()
		}

		// Wait for the remote-connection loops to observe the closed stop
		// channel and exit, so the router is quiesced when Stop returns.
		r.remoteWg.Wait()
	})
}

/* ===================== ACCEPT LOOP ===================== */
func (r *Router) acceptLoop() {
	for {
		select {
		case <-r.stop:
			return
		default:
		}

		conn, err := r.listener.Accept()
		if err != nil {
			select {
			case <-r.stop:
				return
			default:
			}

			r.log.Error("Accept error", "error", err)
			return
		}

		setKeepAlive(conn)

		client := NewClient(conn, r)

		r.mu.Lock()
		r.clients[client] = struct{}{}
		r.mu.Unlock()

		r.log.Info("New connection", "addr", conn.RemoteAddr())

		go client.Run()
	}
}

/* ===================== ROUTING ===================== */

// Register registers a local device under the given NetId and AMS port and
// returns the port it was registered under. A requested port of
// AmsPortUnfixed (0) asks for dynamic assignment: the router picks the lowest
// free port from the client range, under a single lock, so concurrent
// registrations never collide.
func (r *Router) Register(id ams.NetId, port uint16, c *Client) (uint16, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	requested := port
	if port == ams.AmsPortUnfixed {
		assigned, ok := r.assignPortLocked()
		if !ok {
			return 0, fmt.Errorf("no free AMS port in dynamic range %d-%d",
				ams.AmsPortClientFirst, ams.AmsPortClientLast)
		}
		port = assigned
	}

	key := routeKey{netId: id, port: port}
	if existing, ok := r.routes[key]; ok && existing.client != c {
		r.log.Warn("Route already in use, replacing",
			"netid", id,
			"port", port,
		)
	}
	r.routes[key] = &RouteEntry{
		client:        c,
		registeredAt:  time.Now(),
		requestedPort: requested,
	}

	r.log.Info("Route registered",
		"local", r.localNetId,
		"remote", id,
		"port", port,
	)

	return port, nil
}

// assignPortLocked returns the lowest free dynamic port, or false if the
// range is exhausted. Ports of recently disconnected clients whose stale
// notifications are still within their cleanup window are skipped and their
// expired reservations pruned (router_specs.md §4.4). The caller must hold
// r.mu.
func (r *Router) assignPortLocked() (uint16, bool) {
	now := time.Now()
	for port := ams.AmsPortClientFirst; port <= ams.AmsPortClientLast; port++ {
		key := routeKey{netId: r.localNetId, port: port}
		if _, used := r.routes[key]; used {
			continue
		}
		if until, reserved := r.reservedPorts[key]; reserved {
			if now.Before(until) {
				continue
			}
			delete(r.reservedPorts, key)
		}
		return port, true
	}
	return 0, false
}

func (r *Router) Unregister(id ams.NetId, port uint16, c *Client) {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := routeKey{netId: id, port: port}
	if existing, ok := r.routes[key]; ok && existing.client == c {
		delete(r.routes, key)
	}
}

func (r *Router) RemoveClient(c *Client) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.clients, c)

	for key, entry := range r.routes {
		if entry.client == c {
			delete(r.routes, key)
		}
	}

	for netid, client := range r.remotes {
		if client == c {
			delete(r.remotes, netid)
		}
	}
}

/* ===================== FORWARD ===================== */
func (r *Router) Forward(dest ams.NetId, destPort uint16, data []byte) error {
	select {
	case <-r.stop:
		return errors.New("router stopped")
	default:
	}

	var client *Client
	r.mu.RLock()
	entry, ok := r.routes[routeKey{netId: dest, port: destPort}]
	if ok {
		client = entry.client
	} else {
		// No local device: fall back to a remote router registered for the
		// NetId, which routes the port onward.
		client, ok = r.remotes[dest]
	}
	r.mu.RUnlock()

	if !ok {
		return fmt.Errorf("destination not found: %v:%d", dest, destPort)
	}

	// Bound the write with a deadline instead of a goroutine+timer per
	// packet: a stalled destination fails the write itself after
	// forwardTimeout.
	if err := client.conn.SetWriteDeadline(time.Now().Add(forwardTimeout)); err != nil {
		return fmt.Errorf("sending to %v: %w", dest, err)
	}
	err := client.Send(data)
	_ = client.conn.SetWriteDeadline(time.Time{}) // clear: later sends set their own
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fmt.Errorf("timeout sending to %v", dest)
		}
		return err
	}
	return nil
}

// forwardTimeout bounds a single forwarding write; a variable so tests can
// shorten it.
var forwardTimeout = 5 * time.Second

/* ===================== REMOTE CONNECTION ===================== */
// Remote-connection timing knobs; variables so tests can shorten them.
var (
	initialRemoteBackoff = time.Second
	maxRemoteBackoff     = 30 * time.Second
	remoteHealthInterval = 5 * time.Second

	// remoteDialTimeout bounds a single outbound dial so a peer that
	// accepts slowly (or a black-holed address) cannot hold up Stop, which
	// waits for the remote-connection loops.
	remoteDialTimeout = 10 * time.Second
)

// errSelfRemote marks a remote whose address is this router's own listener:
// dialing it connects the router to itself, and adopting that link would
// permanently block the inbound adoption path for its NetId.
var errSelfRemote = errors.New("remote address is this router itself")

// Route-management sentinel errors, mapped to discovery result codes in
// discovery.go.
var (
	errRouteExists    = errors.New("route already exists")
	errRouteNotFound  = errors.New("route not found")
	errRouterStopping = errors.New("router is stopping")
)

// remoteRouterAddress returns the endpoint connectRemote dials for a remote
// router: the standard router port. A package-level variable so tests can
// point it at a local listener.
var remoteRouterAddress = func(rc RemoteConnection) string {
	return net.JoinHostPort(rc.Address, strconv.Itoa(ams.RouterTcpPort))
}

// remoteRouterTLSAddress returns the endpoint a TLS remote is dialed on: the
// standard Secure ADS port (8016). A package-level variable so tests can
// point it at a local TLS listener.
var remoteRouterTLSAddress = func(rc RemoteConnection) string {
	return net.JoinHostPort(rc.Address, strconv.Itoa(ams.SecureRouterTcpPort))
}

// connectRemote maintains one remote route: it dials the peer and adopts
// the connection (first one wins). Failed dials retry with exponential
// backoff; when a live route drops, the next round dials again. The loop
// ends when the router stops or when the route's stop channel is closed
// (DeleteRoute); every wait selects on both so a removal takes effect
// without waiting out a backoff or dial.
func (r *Router) connectRemote(rc RemoteConnection, stop <-chan struct{}) {
	if rc.Type != "TCP_IP" {
		return
	}

	netid, err := ams.ParseNetId(rc.NetId)
	if err != nil {
		r.log.Warn("Invalid NetID", "netid", rc.NetId)
		return
	}

	backoff := initialRemoteBackoff
	for {
		select {
		case <-r.stop:
			return
		case <-stop:
			return
		default:
		}

		// A live route (dialed or dialed-in) is watched instead of
		// re-dialed; when it drops, the next round dials again.
		if r.remoteAlive(netid) {
			select {
			case <-r.stop:
				return
			case <-stop:
				return
			case <-time.After(remoteHealthInterval):
			}
			backoff = initialRemoteBackoff
			continue
		}

		if err := r.dialRemote(rc, netid); err != nil {
			if errors.Is(err, errSelfRemote) {
				// A permanent configuration error: the remote lives at
				// this router's own address, so the outbound dial can
				// never establish a useful link. Give up on it — the
				// route can only come up inbound — instead of retrying
				// forever.
				r.log.Warn("Remote address points at this router; skipping outbound dial",
					"name", rc.Name,
					"netid", rc.NetId,
				)
				return
			}
			r.log.Warn("Remote connect failed",
				"name", rc.Name,
				"netid", rc.NetId,
				"address", rc.Address,
				"error", err,
			)
			select {
			case <-r.stop:
				return
			case <-stop:
				return
			case <-time.After(backoff):
			}
			if backoff < maxRemoteBackoff {
				backoff *= 2
			}
			continue
		}
		backoff = initialRemoteBackoff
	}
}

// dialRemote performs one outbound dial of a remote route: connect and
// adopt the connection (first one wins). The peer adopts the inbound link
// by source IP — the model the official stack uses — when it carries AMS
// traffic (specifications/undocumented_specs.md §3). A remote configured
// with TLS is dialed over Secure ADS instead (see dialRemoteTLS).
func (r *Router) dialRemote(rc RemoteConnection, netid ams.NetId) error {
	if rc.TLSEnabled {
		return r.dialRemoteTLS(rc, netid)
	}

	addr := remoteRouterAddress(rc)

	conn, err := net.DialTimeout("tcp", addr, remoteDialTimeout)
	if err != nil {
		return err
	}
	setKeepAlive(conn)

	if r.isOwnListener(conn.RemoteAddr()) {
		// The dial landed on this router's own listener: the remote is
		// configured with the router's own address. Adopting the link
		// would occupy the NetId's route forever and block the inbound
		// adoption path — refuse the dial and leave the route free for
		// inbound peers.
		_ = conn.Close()
		return fmt.Errorf("dial %s: %w", addr, errSelfRemote)
	}

	client := NewClient(conn, r)
	client.netId = netid
	client.outbound = true
	if !r.adoptRemote(netid, client) {
		// A route for this NetId is already live (e.g. the peer dialed
		// in); this dial is redundant.
		_ = conn.Close()
		return nil
	}

	r.mu.Lock()
	r.clients[client] = struct{}{}
	r.mu.Unlock()

	r.log.Info("Connected remote",
		"name", rc.Name,
		"addr", addr,
	)

	go client.RunWithoutRegister()
	return nil
}

// isOwnListener reports whether a dial to addr would land on one of this
// router's own listeners — i.e. the remote is configured with an address the
// router itself serves. Such a link is a self-connection: adopting it would
// occupy the NetId's route and block the inbound adoption paths for it.
func (r *Router) isOwnListener(addr net.Addr) bool {
	tcpAddr, ok := addr.(*net.TCPAddr)
	if !ok {
		return false
	}
	for _, ln := range []net.Listener{r.listener, r.tlsListener} {
		if ln == nil {
			continue
		}
		if la, ok := ln.Addr().(*net.TCPAddr); ok && la.Port == tcpAddr.Port {
			if la.IP.Equal(tcpAddr.IP) {
				return true
			}
			// A wildcard bind serves every local address on its port, so
			// a dial to any local address on that port is a self-dial too.
			if la.IP.IsUnspecified() && isLocalAddress(tcpAddr.IP) {
				return true
			}
		}
	}
	return false
}

// isLocalAddress reports whether ip belongs to a local network interface.
func isLocalAddress(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if iface, ok := a.(*net.IPNet); ok && iface.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// configuredRemote returns the remote-connection config for netid and
// whether that NetId is a configured remote. Guarded by mu: route
// management mutates remoteCfg at runtime.
func (r *Router) configuredRemote(netid ams.NetId) (RemoteConnection, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rc, ok := r.remoteCfg[netid]
	return rc, ok
}

// remoteMatchesIP returns the NetIds of configured remote routes whose
// address matches ip, in configuration order; IP-match adoption resolves
// ambiguous matches (two remotes sharing one source IP) deterministically.
func (r *Router) remoteMatchesIP(ip net.IP) []ams.NetId {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var matches []ams.NetId
	for _, id := range r.remoteOrder {
		if remoteAddressMatches(r.remoteCfg[id].Address, ip) {
			matches = append(matches, id)
		}
	}
	return matches
}

// remoteAddressMatches reports whether a configured remote address — a bare
// IP or a host:port pair — names ip.
func remoteAddressMatches(address string, ip net.IP) bool {
	parsed := net.ParseIP(address)
	if parsed == nil {
		// Addresses may carry a port; only the host is matched.
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return false
		}
		parsed = net.ParseIP(host)
	}
	return parsed != nil && parsed.Equal(ip)
}

// addRemoteRouteLocked registers rc as the remote route for id and starts
// its connect loop. It fails when the router is stopping or the NetId
// already has a route. The caller must hold mu.
func (r *Router) addRemoteRouteLocked(id ams.NetId, rc RemoteConnection) error {
	select {
	case <-r.stop:
		return errRouterStopping
	default:
	}
	if _, exists := r.remoteCfg[id]; exists {
		return fmt.Errorf("route for %v: %w", id, errRouteExists)
	}
	r.remoteCfg[id] = rc
	r.remoteOrder = append(r.remoteOrder, id)
	stop := make(chan struct{})
	r.remoteStops[id] = stop
	r.remoteWg.Add(1)
	go func() {
		defer r.remoteWg.Done()
		r.connectRemote(rc, stop)
	}()
	return nil
}

// deleteRemoteRouteLocked removes the remote route for id: it ends the
// route's connect loop and drops the live link, which it returns for the
// caller to close outside the lock. It fails when the router is stopping
// or no route for the NetId exists. The caller must hold mu.
func (r *Router) deleteRemoteRouteLocked(id ams.NetId) (RemoteConnection, *Client, error) {
	select {
	case <-r.stop:
		return RemoteConnection{}, nil, errRouterStopping
	default:
	}
	rc, exists := r.remoteCfg[id]
	if !exists {
		return RemoteConnection{}, nil, fmt.Errorf("route for %v: %w", id, errRouteNotFound)
	}
	delete(r.remoteCfg, id)
	for i, oid := range r.remoteOrder {
		if oid == id {
			r.remoteOrder = append(r.remoteOrder[:i], r.remoteOrder[i+1:]...)
			break
		}
	}
	if stop, ok := r.remoteStops[id]; ok {
		close(stop)
		delete(r.remoteStops, id)
	}
	live := r.remotes[id]
	delete(r.remotes, id)
	return rc, live, nil
}

// adoptRemote registers a router-link client for netid. The first
// connection for a NetId wins; later ones are rejected, so two routers
// that dial each other converge on a single link. A NetId without a
// configured route is refused, so a dial in flight when DeleteRoute runs
// cannot re-create the deleted route.
func (r *Router) adoptRemote(netid ams.NetId, c *Client) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, configured := r.remoteCfg[netid]; !configured {
		return false
	}
	if _, exists := r.remotes[netid]; exists {
		return false
	}
	r.remotes[netid] = c
	return true
}

// replaceRemoteDial adopts c as the route for netid, but only when the
// current route is this router's own outbound dial — a redundant link that
// the peer's inbound connection supersedes. The displaced dial is closed;
// its read loop exits and RemoveClient cleans it up. It returns false when
// the route is free or held by an established inbound link, so first-wins
// keeps the existing route and the caller rejects the duplicate.
func (r *Router) replaceRemoteDial(netid ams.NetId, c *Client) bool {
	r.mu.Lock()
	existing, ok := r.remotes[netid]
	if !ok || !existing.outbound {
		r.mu.Unlock()
		return false
	}
	r.remotes[netid] = c
	r.mu.Unlock()

	// Close the displaced dial outside the lock: its read loop fails and
	// RemoveClient drops it, without touching the route now held by c.
	_ = existing.conn.Close()
	return true
}

// remoteAlive reports whether a route for netid is currently adopted.
func (r *Router) remoteAlive(netid ams.NetId) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.remotes[netid]
	return ok
}

// setKeepAlive enables TCP keepalive with a 30-second period so half-open
// connections (a peer that vanished without a FIN, e.g. behind NAT) are
// detected: the read loop then fails, the route is cleaned up and the
// remote-connection loop dials again.
func setKeepAlive(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(30 * time.Second)
	}
}

/* ===================== SECURE ADS ===================== */
// Router-to-router TLS (router_specs.md §3.8). Only this link is secured —
// client→router and server→router connections stay plain AMS/TCP. Each side
// holds a self-signed certificate and pins the peer by its SHA-256
// fingerprint; the handshake verifies through InsecureSkipVerify plus a
// VerifyConnection that rejects a mismatch.

// anyRemoteTLSEnabled reports whether any configured remote is dialed over
// TLS, which requires the router's own certificate even without a listener.
func anyRemoteTLSEnabled(cfg *Config) bool {
	for _, rc := range cfg.AmsRouter.RemoteConnections {
		if rc.TLSEnabled {
			return true
		}
	}
	return false
}

// tlsAcceptLoop accepts inbound Secure ADS connections and hands each to
// handleTLSDial, which performs the TLS handshake off the accept loop.
func (r *Router) tlsAcceptLoop() {
	for {
		select {
		case <-r.stop:
			return
		default:
		}

		conn, err := r.tlsListener.Accept()
		if err != nil {
			select {
			case <-r.stop:
				return
			default:
			}
			r.log.Error("TLS accept error", "error", err)
			return
		}
		go r.handleTLSDial(conn)
	}
}

// handleTLSDial completes one inbound Secure ADS link: wrap the accepted
// connection in TLS and handshake with a deadline (the certificate
// fingerprint is checked in VerifyConnection), exchange TlsConnectInfo as the
// responder, and adopt the peer's NetId through the configured-remote trust
// check.
func (r *Router) handleTLSDial(conn net.Conn) {
	tlsConn := tls.Server(conn, r.tlsServerConfig)
	setKeepAlive(tlsConn.NetConn())

	_ = conn.SetDeadline(time.Now().Add(tlsHandshakeTimeout))
	if err := tlsConn.Handshake(); err != nil {
		r.log.Warn("Secure ADS handshake failed", "error", err, "addr", conn.RemoteAddr())
		_ = conn.Close()
		return
	}

	// Bind the presented certificate to the claimed NetId before
	// acknowledging the link: the claimed remote must be a TLS remote whose
	// pinned fingerprint matches the certificate the peer proved possession
	// of. The handshake check only knows the certificate belongs to some
	// configured remote (the NetId arrives here, in the exchange); without
	// this binding a peer holding one remote's certificate could claim
	// another's NetId and take over its route.
	peerNetId, err := exchangeTlsConnectInfoResponder(tlsConn, r.localNetId, func(info *tlsConnectInfo) error {
		rc, configured := r.configuredRemote(info.NetId)
		if !configured || !rc.TLSEnabled {
			return fmt.Errorf("peer claims the unconfigured or non-TLS remote %v", info.NetId)
		}
		fingerprint, err := leafFingerprint(tlsConn.ConnectionState().PeerCertificates)
		if err != nil {
			return err
		}
		if !strings.EqualFold(fingerprint, rc.TLSFingerprint) {
			return fmt.Errorf("peer certificate does not match the claimed remote %v's fingerprint", info.NetId)
		}
		return nil
	})
	if err != nil {
		r.log.Warn("Secure ADS connect-info exchange failed", "error", err, "addr", conn.RemoteAddr())
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	client := NewClient(tlsConn, r)
	client.tls = true
	client.netId = peerNetId
	if !r.adoptRemote(peerNetId, client) {
		r.log.Warn("Secure ADS remote not adopted", "netid", peerNetId, "addr", conn.RemoteAddr())
		_ = conn.Close()
		return
	}

	r.mu.Lock()
	r.clients[client] = struct{}{}
	r.mu.Unlock()

	r.log.Info("Secure remote connected", "netid", peerNetId, "addr", conn.RemoteAddr())
	go client.RunWithoutRegister()
}

// verifyRemoteFingerprint checks an inbound peer certificate against the
// fingerprints of all configured TLS remotes. The handshake runs before the
// peer's NetId is known (it arrives in TlsConnectInfo), so any configured
// remote's fingerprint is accepted; the exchange then confirms the NetId.
func (r *Router) verifyRemoteFingerprint(cs tls.ConnectionState) error {
	got, err := leafFingerprint(cs.PeerCertificates)
	if err != nil {
		return err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, rc := range r.remoteCfg {
		if rc.TLSEnabled && strings.EqualFold(rc.TLSFingerprint, got) {
			return nil
		}
	}
	return fmt.Errorf("ads tls: peer certificate fingerprint %s does not match any configured remote", got)
}

// dialRemoteTLS performs one outbound Secure ADS dial: TCP connect to the
// peer's TLS port, TLS handshake with the peer's certificate pinned by
// fingerprint, the TlsConnectInfo exchange as requester, and adoption of the
// configured NetId.
func (r *Router) dialRemoteTLS(rc RemoteConnection, netid ams.NetId) error {
	if len(r.tlsCert.Certificate) == 0 {
		return errors.New("tls remote configured but no router certificate is loaded")
	}
	if rc.TLSFingerprint == "" {
		return fmt.Errorf("tls remote %q has no pinned certificate fingerprint", rc.Name)
	}

	addr := remoteRouterTLSAddress(rc)
	conn, err := net.DialTimeout("tcp", addr, remoteDialTimeout)
	if err != nil {
		return err
	}

	if r.isOwnListener(conn.RemoteAddr()) {
		// Same self-dial guard as the plain path: refuse before the
		// handshake so a remote configured with this router's own address
		// cannot occupy its own NetId's route.
		_ = conn.Close()
		return fmt.Errorf("tls dial %s: %w", addr, errSelfRemote)
	}

	tlsConn := tls.Client(conn, newClientTLSConfig(r.tlsCert, rc.TLSFingerprint))
	_ = conn.SetDeadline(time.Now().Add(tlsHandshakeTimeout))
	if err := tlsConn.Handshake(); err != nil {
		_ = conn.Close()
		return fmt.Errorf("tls handshake with %s: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Time{})

	peerNetId, err := exchangeTlsConnectInfoRequester(tlsConn, r.localNetId)
	if err != nil {
		_ = conn.Close()
		return err
	}
	if peerNetId != netid {
		// The peer identifies itself with a different NetId than the one
		// configured for this route: a misconfiguration, not a link to
		// adopt.
		_ = conn.Close()
		return fmt.Errorf("tls peer at %s reported netid %v, configured %v", addr, peerNetId, netid)
	}

	setKeepAlive(tlsConn.NetConn())

	client := NewClient(tlsConn, r)
	client.tls = true
	client.netId = netid
	client.outbound = true
	if !r.adoptRemote(netid, client) {
		// A route for this NetId is already live (e.g. the peer dialed
		// in); this dial is redundant.
		_ = conn.Close()
		return nil
	}

	r.mu.Lock()
	r.clients[client] = struct{}{}
	r.mu.Unlock()

	r.log.Info("Connected secure remote", "name", rc.Name, "addr", addr, "netid", peerNetId)
	go client.RunWithoutRegister()
	return nil
}

/* ===================== PERSISTENCE ===================== */

// persistRoutes rewrites the config file Start read so its
// RemoteConnections match the live route table. It preserves JSON fields
// the Config struct does not model and replaces the file atomically
// (temp file + rename), so a crash mid-write leaves the previous file
// intact. Writes are serialized, and each one snapshots the live table
// under mu, so the file converges to the final live state even under
// concurrent route changes. It is a no-op for routers started via
// start(cfg), which have no config file to persist to.
func (r *Router) persistRoutes() error {
	if r.configPath == "" {
		return nil
	}

	r.persistMu.Lock()
	defer r.persistMu.Unlock()

	r.mu.RLock()
	conns := make([]map[string]any, 0, len(r.remoteOrder))
	for _, id := range r.remoteOrder {
		rc := r.remoteCfg[id]
		entry := map[string]any{
			"Name":    rc.Name,
			"Address": rc.Address,
			"NetId":   rc.NetId,
			"Type":    rc.Type,
		}
		// Carry the Secure ADS fields so a runtime route change does not
		// drop the TLS settings from the file; the official router
		// ignores unknown fields, and non-TLS remotes stay unchanged.
		if rc.TLSEnabled {
			entry["TLSEnabled"] = true
			if rc.TLSFingerprint != "" {
				entry["TLSFingerprint"] = rc.TLSFingerprint
			}
		}
		conns = append(conns, entry)
	}
	r.mu.RUnlock()

	data, err := os.ReadFile(r.configPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", r.configPath, err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parse %s: %w", r.configPath, err)
	}
	amsRouter, ok := raw["AmsRouter"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s: no AmsRouter object", r.configPath)
	}
	amsRouter["RemoteConnections"] = conns

	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", r.configPath, err)
	}

	tmp := r.configPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, r.configPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", r.configPath, err)
	}
	return nil
}
