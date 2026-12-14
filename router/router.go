package router

import (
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

// routeKey identifies a local route by AMS NetId and port. Local devices
// share the router's NetId and are told apart by their AMS port.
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

	listener net.Listener
	log      *slog.Logger

	stop chan struct{}
	once sync.Once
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

	netid, err := ams.ParseNetId(cfg.AmsRouter.NetId)
	if err != nil {
		return fmt.Errorf("failed to init router: %w", err)
	}

	r.localNetId = netid
	r.log.Info("Local NetID", "netid", netid)

	// TcpPort is optional (official appsettings.json schema); 0 or absent
	// selects the standard AMS/TCP router port.
	port := cfg.AmsRouter.TcpPort
	if port <= 0 {
		port = ams.RouterTcpPort
	}

	// ListenAddress is optional; empty binds loopback only.
	addr := cfg.AmsRouter.ListenAddress
	if addr == "" {
		addr = "127.0.0.1"
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", addr, port))
	if err != nil {
		if errors.Is(err, syscall.Errno(10013)) {
			r.log.Warn("Ads Router disabled: port bind failed")
			return nil
		}
		return fmt.Errorf("failed to start ADS router: %w", err)
	}

	r.listener = ln
	r.log.Info("ADS Router started", "address", ln.Addr().String())

	for _, rc := range cfg.AmsRouter.RemoteConnections {
		go r.connectRemote(rc)
	}

	go r.acceptLoop()

	return nil
}

/* ===================== STOP ===================== */

func (r *Router) Stop() {
	r.once.Do(func() {
		r.log.Info("Ads router stop")

		close(r.stop)

		// Closing the listener unblocks acceptLoop's Accept; it then observes
		// the closed stop channel and returns. The field is intentionally not
		// nilled here: acceptLoop reads it without a lock, so writing it would
		// race (once.Do already prevents a double close).
		if r.listener != nil {
			_ = r.listener.Close()
		}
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

		client := NewClient(conn, r)

		r.mu.Lock()
		r.clients[client] = struct{}{}
		r.mu.Unlock()

		r.log.Info("New connection", "addr", conn.RemoteAddr())

		go client.Run()
	}
}

/* ===================== ROUTING ===================== */

// Register registers a local device under the given NetId and AMS port. A
// requested port of AmsPortUnfixed (0) asks for dynamic assignment: the
// router picks the lowest free port from the client range, mirroring the
// official TwinCAT router. Assignment and registration happen under a single
// lock, so concurrent registrations never hand out the same port. It returns
// the port the device was registered under.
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

// assignPortLocked returns the lowest free port in the dynamic client port
// range, or false if the range is exhausted. The caller must hold r.mu.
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

// localPeer looks up the local device registered under the given route key,
// or nil when no local route exists (or the key names a remote router).
// Used by the disconnect announcement (notifyPeersClosed): only local
// endpoints get peer-closed notes.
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
		// No local device on this NetId+port: fall back to a remote router
		// registered for the NetId, which routes the port onward.
		client, ok = r.remotes[dest]
	}
	r.mu.RUnlock()

	if !ok {
		return fmt.Errorf("destination not found: %v:%d", dest, destPort)
	}

	// Bound the write with a deadline instead of spawning a goroutine and a
	// timer per packet: a stalled destination then fails the write itself
	// (after forwardTimeout) rather than leaving a blocked sender and a live
	// timer behind. The stop channel is checked above; a write in flight is
	// bounded by the deadline anyway.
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

// forwardTimeout bounds a single forwarding write to a destination. It is a
// variable so tests can shorten it; production keeps the 5-second bound.
var forwardTimeout = 5 * time.Second

/* ===================== REMOTE CONNECTION ===================== */

// remoteRouterAddress returns the endpoint connectRemote dials for a remote
// router connection. It is a package-level variable so tests can point it at
// a local listener; production always uses the standard AMS/TCP port, since
// the official route schema carries no per-route port.
var remoteRouterAddress = func(rc RemoteConnection) string {
	return net.JoinHostPort(rc.Address, strconv.Itoa(ams.RouterTcpPort))
}

func (r *Router) connectRemote(rc RemoteConnection) {
	if rc.Type != "TCP_IP" {
		return
	}

	select {
	case <-r.stop:
		return
	default:
	}

	addr := remoteRouterAddress(rc)

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		r.log.Warn("Remote connect failed",
			"name", rc.Name,
			"netid", rc.NetId,
			"address", rc.Address,
		)
		return
	}

	netid, err := ams.ParseNetId(rc.NetId)
	if err != nil {
		r.log.Warn("Invalid NetID", "netid", rc.NetId)
		_ = conn.Close()
		return
	}

	client := NewClient(conn, r)
	client.netId = netid

	r.mu.Lock()
	r.clients[client] = struct{}{}
	r.remotes[netid] = client
	r.mu.Unlock()

	r.log.Info("Connected remote",
		"name", rc.Name,
		"addr", addr,
	)

	go client.RunWithoutRegister()
}
