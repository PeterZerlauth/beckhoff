package router

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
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

type Router struct {
	mu sync.RWMutex

	localNetId ams.NetId

	routes  map[routeKey]*Client  // local devices, by NetId + port
	remotes map[ams.NetId]*Client // remote routers, by NetId only
	clients map[*Client]struct{}

	// remoteCfg maps the NetIds of configured TCP_IP remote connections;
	// inbound router hellos are adopted only for these NetIds. Written once
	// in start, read-only afterwards.
	remoteCfg map[ams.NetId]RemoteConnection

	// remoteOrder lists the configured remote NetIds in configuration
	// order; IP-match adoption resolves ambiguous matches (two remotes
	// sharing one source IP) deterministically. Written once in start.
	remoteOrder []ams.NetId

	listener net.Listener
	log      *slog.Logger

	// tcpPort is the configured TCP router port, echoed in the AMS/UDP
	// discovery response's address field.
	tcpPort uint16

	// discoveryPc is the AMS/UDP discovery responder socket (up only when
	// UdpDiscoveryPort is configured). Nil/unused otherwise. Like the
	// listeners it is written once in start and read without a lock.
	discoveryPc net.PacketConn

	// TLS material for secure remote links: the listener (up only when a
	// remote is configured with Tls), the router certificate and the
	// TrustOnFirstUse store (guarded by tlsMu). Nil/empty when unused.
	tlsListener net.Listener
	tlsCert     tls.Certificate
	knownFp     map[ams.NetId]string
	tlsMu       sync.Mutex

	stop chan struct{}
	once sync.Once

	// remoteWg tracks the connectRemote goroutines started in start; Stop
	// waits for them so a caller can observe a quiesced router (and tests
	// can restore package-level seams without racing a live goroutine).
	remoteWg sync.WaitGroup
}

func NewRouter() *Router {
	return &Router{
		routes:  make(map[routeKey]*Client),
		remotes: make(map[ams.NetId]*Client),
		clients: make(map[*Client]struct{}),
		log:     logger.GetLogger("", 7).Log(),
		stop:    make(chan struct{}),
	}
}

/* ===================== START ===================== */

func (r *Router) Start() error {
	cfg, err := LoadConfig("settings.json")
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

	// Validate the secure-remote configuration up front: a bad pin or a
	// contradictory flag must fail the start, not the first dial. Fingers
	// are normalised in place — they are compared byte-exact later.
	for i := range cfg.AmsRouter.RemoteConnections {
		rc := &cfg.AmsRouter.RemoteConnections[i]
		if rc.Tls == nil {
			continue
		}
		if rc.OfficialPeer {
			return fmt.Errorf("remote %q: OfficialPeer and Tls are mutually exclusive — official routers have no TLS endpoint", rc.Name)
		}
		if rc.Tls.Fingerprint != "" {
			pin, err := parseFingerprint(rc.Tls.Fingerprint)
			if err != nil {
				return fmt.Errorf("remote %q: %w", rc.Name, err)
			}
			rc.Tls.Fingerprint = pin
		}
		if rc.Tls.Fingerprint == "" && !rc.Tls.TrustOnFirstUse && rc.Tls.CAFile == "" {
			return fmt.Errorf("remote %q: Tls requires Fingerprint, TrustOnFirstUse or CAFile", rc.Name)
		}
	}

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

	// remoteCfg is the trust anchor for inbound router hellos: only
	// configured remote NetIds may adopt a route. Invalid NetIds are
	// skipped here; connectRemote reports them.
	r.remoteCfg = make(map[ams.NetId]RemoteConnection, len(cfg.AmsRouter.RemoteConnections))
	for _, rc := range cfg.AmsRouter.RemoteConnections {
		if rc.Type != "TCP_IP" {
			continue
		}
		id, err := ams.ParseNetId(rc.NetId)
		if err != nil {
			continue
		}
		r.remoteCfg[id] = rc
		r.remoteOrder = append(r.remoteOrder, id)
	}

	// Secure remotes: load the pin store and the router certificate and
	// bring up the TLS listener (port 8016 unless TlsPort overrides). The
	// listener only comes up when a remote is configured with Tls — plain
	// deployments keep the standard port to themselves.
	if hasTlsRemote(cfg) {
		known, err := loadKnownFingerprints()
		if err != nil {
			return err
		}
		r.knownFp = known

		cert, err := loadOrGenerateTlsCert(netid.String())
		if err != nil {
			return fmt.Errorf("TLS certificate: %w", err)
		}
		r.tlsCert = cert

		tlsPort := cfg.AmsRouter.TlsPort
		if tlsPort <= 0 {
			tlsPort = ams.RouterTlsPort
		}
		tlsLn, err := listenRetry(addr, tlsPort)
		if err != nil {
			return fmt.Errorf("TLS listener: %w", err)
		}
		r.tlsListener = tlsLn
		r.log.Info("AMS TLS router started", "address", tlsLn.Addr().String())
		go r.acceptTlsLoop()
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

	for _, rc := range cfg.AmsRouter.RemoteConnections {
		r.remoteWg.Add(1)
		go func() {
			defer r.remoteWg.Done()
			r.connectRemote(rc)
		}()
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

		close(r.stop)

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

// hasTlsRemote reports whether any remote is configured for a TLS link.
func hasTlsRemote(cfg *Config) bool {
	for _, rc := range cfg.AmsRouter.RemoteConnections {
		if rc.Tls != nil {
			return true
		}
	}
	return false
}

// acceptTlsLoop accepts inbound secure remote links. The TLS handshake
// carries no identity check — the peer's NetId arrives in the router hello,
// and the fingerprint pin is enforced there (Client.verifyRemoteTls).
func (r *Router) acceptTlsLoop() {
	for {
		select {
		case <-r.stop:
			return
		default:
		}

		raw, err := r.tlsListener.Accept()
		if err != nil {
			select {
			case <-r.stop:
				return
			default:
			}

			r.log.Error("TLS accept error", "error", err)
			return
		}

		setKeepAlive(raw)
		tc := tls.Server(raw, tlsServerConfig(r.tlsCert))
		if err := tc.Handshake(); err != nil {
			r.log.Warn("TLS handshake failed", "addr", raw.RemoteAddr(), "error", err)
			_ = raw.Close()
			continue
		}

		client := NewClient(tc, r)

		r.mu.Lock()
		r.clients[client] = struct{}{}
		r.mu.Unlock()

		r.log.Info("New secure connection", "addr", tc.RemoteAddr())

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

	if port == ams.AmsPortUnfixed {
		assigned, ok := r.assignPortLocked()
		if !ok {
			return 0, fmt.Errorf("no free AMS port in dynamic range %d-%d",
				ams.AmsPortClientFirst, ams.AmsPortClientLast)
		}
		port = assigned
	}

	key := routeKey{netId: id, port: port}
	if existing, ok := r.routes[key]; ok && existing != c {
		r.log.Warn("Route already in use, replacing",
			"netid", id,
			"port", port,
		)
	}
	r.routes[key] = c

	r.log.Info("Route registered",
		"local", r.localNetId,
		"remote", id,
		"port", port,
	)

	return port, nil
}

// assignPortLocked returns the lowest free dynamic port, or false if the
// range is exhausted. The caller must hold r.mu.
func (r *Router) assignPortLocked() (uint16, bool) {
	for port := ams.AmsPortClientFirst; port <= ams.AmsPortClientLast; port++ {
		if _, used := r.routes[routeKey{netId: r.localNetId, port: port}]; !used {
			return port, true
		}
	}
	return 0, false
}

func (r *Router) Unregister(id ams.NetId, port uint16, c *Client) {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := routeKey{netId: id, port: port}
	if existing, ok := r.routes[key]; ok && existing == c {
		delete(r.routes, key)
	}
}

func (r *Router) RemoveClient(c *Client) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.clients, c)

	for key, client := range r.routes {
		if client == c {
			delete(r.routes, key)
		}
	}

	for netid, client := range r.remotes {
		if client == c {
			delete(r.remotes, netid)
		}
	}
}

// localPeer returns the local device under the given route key, or nil when
// there is no local route or the key names a remote router.
func (r *Router) localPeer(key routeKey) *Client {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.routes[key]
}

/* ===================== FORWARD ===================== */

func (r *Router) Forward(dest ams.NetId, destPort uint16, data []byte) error {
	select {
	case <-r.stop:
		return errors.New("router stopped")
	default:
	}

	r.mu.RLock()
	client, ok := r.routes[routeKey{netId: dest, port: destPort}]
	if !ok {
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
// permanently block the inbound adoption path (IP match / router hello) for
// its NetId.
var errSelfRemote = errors.New("remote address is this router itself")

// remoteRouterAddress returns the endpoint connectRemote dials for a remote
// router: the TLS port for secure remotes, the standard router port
// otherwise. A package-level variable so tests can point it at a local
// listener.
var remoteRouterAddress = func(rc RemoteConnection) string {
	port := ams.RouterTcpPort
	if rc.Tls != nil {
		port = ams.RouterTlsPort
	}
	return net.JoinHostPort(rc.Address, strconv.Itoa(port))
}

// connectRemote maintains one remote route: it dials the peer, adopts the
// connection (first one wins) and announces itself with a router hello.
// Failed dials retry with exponential backoff; when a live route drops, the
// next round dials again.
func (r *Router) connectRemote(rc RemoteConnection) {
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
		default:
		}

		// A live route (dialed or dialed-in) is watched instead of
		// re-dialed; when it drops, the next round dials again.
		if r.remoteAlive(netid) {
			select {
			case <-r.stop:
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

// dialRemote performs one outbound dial of a remote route: connect, adopt
// the connection (first one wins) and announce ourselves with a router
// hello. Official routers never send hellos — they adopt inbound links by
// source IP at accept time — and close connections carrying frames they do
// not know, so remotes flagged OfficialPeer skip the announcement
// (specs/README.md §3.4).
func (r *Router) dialRemote(rc RemoteConnection, netid ams.NetId) error {
	addr := remoteRouterAddress(rc)

	var conn net.Conn
	if rc.Tls != nil {
		tlsCfg, err := r.tlsDialConfig(rc, netid)
		if err != nil {
			return err
		}
		raw, err := net.DialTimeout("tcp", addr, remoteDialTimeout)
		if err != nil {
			return err
		}
		setKeepAlive(raw)
		tc := tls.Client(raw, tlsCfg)
		if err := tc.Handshake(); err != nil {
			// The pin refused the peer (or the peer refused ours): the
			// connection dies here — there is no plaintext fallback.
			_ = raw.Close()
			return err
		}
		conn = tc
	} else {
		c, err := net.DialTimeout("tcp", addr, remoteDialTimeout)
		if err != nil {
			return err
		}
		setKeepAlive(c)
		conn = c
	}

	if r.isOwnListener(conn.RemoteAddr()) {
		// The dial landed on this router's own listener: the remote is
		// configured with the router's own address. Adopting the link
		// would occupy the NetId's route forever and block the inbound
		// adoption paths (IP match / router hello) — refuse the dial and
		// leave the route free for inbound peers.
		_ = conn.Close()
		return fmt.Errorf("dial %s: %w", addr, errSelfRemote)
	}

	client := NewClient(conn, r)
	client.netId = netid
	if !r.adoptRemote(netid, client) {
		// A route for this NetId is already live (e.g. the peer dialed
		// in); this dial is redundant.
		_ = conn.Close()
		return nil
	}

	r.mu.Lock()
	r.clients[client] = struct{}{}
	r.mu.Unlock()

	// The hello announces the sender's own NetId; the peer adopts the
	// link under that NetId. Official peers never see it: they adopt by
	// source IP and would close the connection on the unknown frame.
	if !rc.OfficialPeer {
		frame := make([]byte, ams.TcpHeaderSize+ams.RouterHelloSize)
		binary.LittleEndian.PutUint16(frame[0:2], ams.AmsTcpCmdRouterHello)
		binary.LittleEndian.PutUint32(frame[2:6], ams.RouterHelloSize)
		copy(frame[ams.TcpHeaderSize:], ams.BuildRouterHello(r.localNetId))
		if err := client.Send(frame); err != nil {
			r.RemoveClient(client)
			_ = conn.Close()
			return err
		}
	}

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
		la, ok := ln.Addr().(*net.TCPAddr)
		if !ok || la.Port != tcpAddr.Port {
			continue
		}
		if la.IP.Equal(tcpAddr.IP) {
			return true
		}
		// A wildcard bind serves every local address on its port, so a
		// dial to any local address on that port is a self-dial too.
		if la.IP.IsUnspecified() && isLocalAddress(tcpAddr.IP) {
			return true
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
// whether that NetId is a configured remote. remoteCfg is written once in
// start, so reads need no lock.
func (r *Router) configuredRemote(netid ams.NetId) (RemoteConnection, bool) {
	rc, ok := r.remoteCfg[netid]
	return rc, ok
}

// adoptRemote registers a router-link client for netid. The first
// connection for a NetId wins; later ones are rejected, so two routers
// that dial each other converge on a single link.
func (r *Router) adoptRemote(netid ams.NetId, c *Client) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.remotes[netid]; exists {
		return false
	}
	r.remotes[netid] = c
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
