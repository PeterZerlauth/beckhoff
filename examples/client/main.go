// Command client connects to the example server through the local router and
// exercises the main read/write surface: a typed read, a name-based
// read/write round trip, an RPC call, and an on-change notification
// subscription. Start examples/router and examples/server first, then run
// this program; it prints the results and exits.
package main

import (
	"encoding/binary"
	"log"
	"math"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
)

func main() {
	c := client.NewClient()
	c.SetTimeout(5 * time.Second)
	// The example router's NetId (from examples/router/settings.json) and
	// the example server's port.
	if err := c.Connect("192.168.1.20.1.1", 25000); err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	// Typed read: the server's counter (UDINT at (1,0)), bumped once a
	// second.
	counter, err := c.ReadUDINT(1, 0)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("MAIN.nCounter = %d", counter)

	// Name-based read of the greeting string (NUL-padded).
	greeting := make([]byte, 32)
	if err := c.ReadByName("MAIN.sGreeting", greeting); err != nil {
		log.Fatal(err)
	}
	log.Printf("MAIN.sGreeting = %q", trimNUL(greeting))

	// Name-based write: set the level (REAL at (1,4)) to 7.25 and read it
	// back typed.
	level := make([]byte, 4)
	binary.LittleEndian.PutUint32(level, math.Float32bits(7.25))
	if err := c.WriteByName("MAIN.fLevel", level); err != nil {
		log.Fatal(err)
	}
	got, err := c.ReadREAL(1, 4)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("MAIN.fLevel = %g after write", got)

	// RPC: FB_Math#M_Add returns the sum of two LREAL fields.
	rpcOut := make([]byte, 8)
	rpcIn := make([]byte, 16)
	binary.LittleEndian.PutUint64(rpcIn[0:8], math.Float64bits(1.5))
	binary.LittleEndian.PutUint64(rpcIn[8:16], math.Float64bits(2.25))
	if err := c.InvokeRpcMethod("FB_Math", "M_Add", rpcOut, rpcIn); err != nil {
		log.Fatal(err)
	}
	log.Printf("FB_Math#M_Add(1.5, 2.25) = %g",
		math.Float64frombits(binary.LittleEndian.Uint64(rpcOut)))

	// Notification: subscribe to the counter on-change and print the next
	// push (the server's ticker fires once a second).
	changed := make(chan client.DeviceNotification, 1)
	handle, err := c.AddDeviceNotificationByName("MAIN.nCounter",
		ads.AdsTransServerOnCha, 50*time.Millisecond, 0,
		func(n client.DeviceNotification) {
			select {
			case changed <- n:
			default:
			}
		})
	if err != nil {
		log.Fatal(err)
	}
	defer c.DeleteDeviceNotification(handle)

	select {
	case n := <-changed:
		log.Printf("notification: MAIN.nCounter changed to %d at %s",
			binary.LittleEndian.Uint32(n.Data), n.Timestamp)
	case <-time.After(10 * time.Second):
		log.Fatal("no notification within 10s")
	}
}

// trimNUL cuts a NUL-padded string buffer at the first NUL.
func trimNUL(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
