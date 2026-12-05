package netroute

import (
	"log/slog"
	"sync"
	"syscall"
)

// IP_UNICAST_IF and IPV6_UNICAST_IF, from ws2ipdef.h; the syscall package does
// not name them.
const (
	ipUnicastIF   = 31
	ipv6UnicastIF = 31
)

// bindWarned keeps a refused option to one log line per adapter.
var bindWarned sync.Map

// bindControl names the interface on the socket. With the source address
// already bound, Windows' strong host model sends from that adapter; this
// makes the choice explicit for the route lookup too. IPv4 takes the index in
// network byte order, IPv6 in host order — that is the API, not a slip.
//
// A refusal is logged and the connection goes ahead on the bound source
// address, which on Windows already decides the adapter: failing every
// session over the belt when the braces hold would be the worse outcome.
func bindControl(index int, name string) func(network, address string, c syscall.RawConn) error {
	return func(network, _ string, c syscall.RawConn) error {
		var opErr error
		err := c.Control(func(fd uintptr) {
			h := syscall.Handle(fd)
			if network == "tcp6" || network == "udp6" {
				opErr = syscall.SetsockoptInt(h, syscall.IPPROTO_IPV6, ipv6UnicastIF, index)
			} else {
				opErr = syscall.SetsockoptInt(h, syscall.IPPROTO_IP, ipUnicastIF, int(htonl(uint32(index))))
			}
		})
		if err != nil {
			return err
		}
		if opErr != nil {
			if _, seen := bindWarned.LoadOrStore(name, true); !seen {
				slog.Warn("could not pin the connection to the adapter — relying on its address",
					"adapter", name, "index", index, "err", opErr)
			}
		}
		return nil
	}
}

func htonl(v uint32) uint32 {
	return v>>24 | (v>>8)&0xff00 | (v<<8)&0xff0000 | v<<24
}
