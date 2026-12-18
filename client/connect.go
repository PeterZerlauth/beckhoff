package client

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/allocator"
	"github.com/PeterZerlauth/beckhoff/ams"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

/* ===================== CONNECT ======================== */
func (c *Client) Connect(netid string, port uint16) error {
	nid, err := ams.ParseNetId(netid)
	if err != nil {
		return err
	}
	return c.ConnectAddress(ams.Address{NetId: nid, Port: port})
}

// ConnectAddress establishes a connection to the given ADS device address.
func (c *Client) ConnectAddress(addr ams.Address) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.conn != nil {
		return errors.New("ads client: already connected")
	}

	routerAddr := c.routerAddr
	if routerAddr == "" {
		routerAddr = defaultRouterAddress
	}

	conn, err := net.DialTimeout("tcp", routerAddr, c.timeout)
	if err != nil {
		return fmt.Errorf("ads client: dial router: %w", err)
	}

	// The router assigns this client's AMS source port during registration
	// (register sends UNFIXEDPORT and adopts the assigned address), so
	// multiple clients on this host each get a distinct route.
	if err := c.register(conn); err != nil {
		_ = conn.Close()
		return err
	}

	// Clear the handshake read deadlines: operation timeouts are enforced
	// by do()'s select, not by connection deadlines.
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})

	c.conn = conn
	c.addr = addr

	go c.readLoop(conn)

	return nil
}
