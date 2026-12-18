package main

import (
	"fmt"
	"net"
)

// loopbackAddrOnly refuses any non-loopback listen address. This proxy
// carries provider credentials and is a per-user convenience: it must never
// be reachable from the network.
func loopbackAddrOnly(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("fallback: invalid listen address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("fallback: refusing to bind non-loopback address %q", addr)
}
