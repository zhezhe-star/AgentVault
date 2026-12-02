//go:build !unix

package proxy

import "net"

// listenReusePort is the plain bind for platforms without SO_REUSEPORT in
// the syscall package; hot handoff degrades to the stop→start fallback.
func listenReusePort(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
