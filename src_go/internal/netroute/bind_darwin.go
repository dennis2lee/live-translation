package netroute

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// bindControl names the interface on the socket. On macOS a source address
// alone does not choose the interface — the route does — and IP_BOUND_IF is
// what scopes the route to the adapter.
func bindControl(index int, _ string) func(network, address string, c syscall.RawConn) error {
	return func(network, _ string, c syscall.RawConn) error {
		var opErr error
		err := c.Control(func(fd uintptr) {
			if network == "tcp6" || network == "udp6" {
				opErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, index)
			} else {
				opErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, index)
			}
		})
		if err != nil {
			return err
		}
		return opErr
	}
}
