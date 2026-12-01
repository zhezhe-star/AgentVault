//go:build unix

package proxy

import (
	"context"
	"net"
	"syscall"
)

// listenReusePort binds addr with SO_REUSEPORT so a replacement process can
// take over the port while this one is still draining (zero-downtime
// deploy). For the sole listener the option is inert.
func listenReusePort(addr string) (net.Listener, error) {
	var lc net.ListenConfig
	lc.Control = func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEPORT, 1)
		}); err != nil {
			return err
		}
		return serr
	}
	return lc.Listen(context.Background(), "tcp", addr)
}
