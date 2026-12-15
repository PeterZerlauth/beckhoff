package adsutility

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// udpListener binds a UDP socket on loopback and returns it with its port.
func udpListener(t *testing.T) (*net.UDPConn, int) {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc.(*net.UDPConn), pc.LocalAddr().(*net.UDPAddr).Port
}

// answer builds a ServerInfo response for a request's invoke ID.
func answer(req *Message, netID ams.NetId, computerName string) []byte {
	resp := &Message{
		InvokeID:  req.InvokeID,
		ServiceID: ServiceServerInfo,
		Response:  true,
		Address:   Address{NetID: netID, Port: 48898},
		Tags: []Tag{
			ResultTag(0),
			NetIDTag(netID),
			StringTag(TagComputerName, computerName),
			StringTag(TagDescription, "test responder"),
		},
	}
	data, err := Marshal(resp)
	if err != nil {
		panic(err)
	}
	return data
}

func TestDiscoverUnicast(t *testing.T) {
	netID, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	pc, port := udpListener(t)
	go func() {
		buf := make([]byte, 4096)
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		req, err := Unmarshal(buf[:n])
		if err != nil || req.ServiceID != ServiceServerInfo || req.Response {
			return
		}
		_, _ = pc.WriteTo(answer(req, netID, "TC-Host"), from)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	infos, err := Discover(ctx, Options{
		Address: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Timeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(infos) != 1 {
		t.Fatalf("infos = %d, want 1", len(infos))
	}
	info := infos[0]
	if info.NetID != netID {
		t.Errorf("NetID = %v, want %v", info.NetID, netID)
	}
	if info.ComputerName != "TC-Host" {
		t.Errorf("ComputerName = %q, want TC-Host", info.ComputerName)
	}
	if info.Description != "test responder" {
		t.Errorf("Description = %q", info.Description)
	}
	if info.Address != "127.0.0.1" {
		t.Errorf("Address = %q, want 127.0.0.1", info.Address)
	}
	if info.Message == nil || !info.Message.Response {
		t.Error("Message missing or not a response")
	}
}

func TestDiscoverDedupsAndSorts(t *testing.T) {
	netID1, _ := ams.ParseNetId("10.0.0.2.1.1")
	netID2, _ := ams.ParseNetId("192.168.1.20.1.1")
	pc, port := udpListener(t)

	// Answer the single request three times: first NetId twice, then the
	// second — dedup must leave two, sorted by NetId string.
	go func() {
		buf := make([]byte, 4096)
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		req, err := Unmarshal(buf[:n])
		if err != nil {
			return
		}
		for _, id := range []ams.NetId{netID1, netID1, netID2} {
			resp := &Message{
				InvokeID:  req.InvokeID,
				ServiceID: ServiceServerInfo,
				Response:  true,
				Tags:      []Tag{ResultTag(0), NetIDTag(id)},
			}
			data, _ := Marshal(resp)
			_, _ = pc.WriteTo(data, from)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	infos, err := Discover(ctx, Options{
		Address: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Timeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("infos = %d, want 2 (deduped)", len(infos))
	}
	// Sorted by NetId string: "10.0.0.2.1.1" < "192.168.1.20.1.1".
	if infos[0].NetID != netID1 || infos[1].NetID != netID2 {
		t.Errorf("order = [%v %v], want [%v %v]",
			infos[0].NetID, infos[1].NetID, netID1, netID2)
	}
}

func TestDiscoverNoAnswer(t *testing.T) {
	pc, port := udpListener(t)
	// A socket that swallows the request and never answers.
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	infos, err := Discover(ctx, Options{
		Address: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Timeout: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(infos) != 0 {
		t.Errorf("infos = %d, want 0", len(infos))
	}
}

func TestDiscoverContextCancel(t *testing.T) {
	pc, port := udpListener(t)
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := Discover(ctx, Options{
		Address: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
		Timeout: 5 * time.Second,
	})
	if err == nil {
		t.Fatal("want context error")
	}
}
