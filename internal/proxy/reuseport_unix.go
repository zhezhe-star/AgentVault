//go:build unix

package proxy

import (
	"context"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// listenReusePort binds addr with SO_REUSEPORT so a replacement process can
// take over the port while this one is still draining (zero-downtime
// deploy). For the sole listener the option is inert. x/sys/unix rather
// than syscall: syscall.SO_REUSEPORT is not defined on every unix GOOS the
// CI builds.
func listenReusePort(addr string) (net.Listener, error) {
	var lc net.ListenConfig
	lc.Control = func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		}); err != nil {
			return err
		}
		return serr
	}
	return lc.Listen(context.Background(), "tcp", addr)
}
