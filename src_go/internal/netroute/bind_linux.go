package netroute

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// bindControl binds the socket to the device by name.
func bindControl(_ int, name string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var opErr error
		err := c.Control(func(fd uintptr) {
			opErr = unix.BindToDevice(int(fd), name)
		})
		if err != nil {
			return err
		}
		return opErr
	}
}
