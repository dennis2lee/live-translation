//go:build !darwin && !windows && !linux

package netroute

import "syscall"

// bindControl does nothing here: the source address is all there is.
func bindControl(int, string) func(network, address string, c syscall.RawConn) error {
	return nil
}
