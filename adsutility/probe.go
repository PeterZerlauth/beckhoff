package adsutility

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// DefaultProbeTimeout bounds a single probe when none is configured.
const DefaultProbeTimeout = 3 * time.Second

// ProbeResult is the outcome of one single-target probe.
type ProbeResult struct {
	// Host is the address as given (host name or IP).
	Host string
	// Port is the AMS/TCP port that was dialed.
	Port int
	// ResolveIP is the resolved address when Host is a name; empty for a
	// literal IP or when resolution failed.
	ResolveIP string
	// Reachable reports whether the TCP connection succeeded.
	Reachable bool
	// Err is the resolve or dial error when Reachable is false.
	Err error
}

// Probe resolves host and dials its AMS/TCP router port with a timeout,
// reporting reachability. Port zero or less selects the standard router
// port (48898); timeout zero or less selects DefaultProbeTimeout.
func Probe(ctx context.Context, host string, port int, timeout time.Duration) ProbeResult {
	result := ProbeResult{Host: host}
	if port <= 0 {
		port = ams.RouterTcpPort
	}
	result.Port = port
	if timeout <= 0 {
		timeout = DefaultProbeTimeout
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		result.Err = err
		return result
	}
	_ = conn.Close()
	result.Reachable = true
	if net.ParseIP(host) == nil {
		if addresses, lookupErr := net.LookupHost(host); lookupErr == nil && len(addresses) > 0 {
			result.ResolveIP = addresses[0]
		}
	}
	return result
}

// ProbeAll probes every host concurrently (bounded by workers; zero or less
// selects one worker per host) and returns the results keyed by host.
func ProbeAll(ctx context.Context, hosts []string, port int, timeout time.Duration, workers int) map[string]ProbeResult {
	results := make(map[string]ProbeResult, len(hosts))
	if len(hosts) == 0 {
		return results
	}
	if workers <= 0 || workers > len(hosts) {
		workers = len(hosts)
	}
	jobs := make(chan string)
	var wait sync.WaitGroup
	var mutex sync.Mutex
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for host := range jobs {
				result := Probe(ctx, host, port, timeout)
				mutex.Lock()
				results[host] = result
				mutex.Unlock()
			}
		}()
	}
	for _, host := range hosts {
		select {
		case <-ctx.Done():
			close(jobs)
			wait.Wait()
			return results
		case jobs <- host:
		}
	}
	close(jobs)
	wait.Wait()
	return results
}
