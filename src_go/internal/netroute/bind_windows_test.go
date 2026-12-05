package netroute

import (
	"context"
	"net"
	"syscall"
	"testing"
	"unsafe"
)

// The interface is named on the socket, in the byte order Windows reads, and
// the connection leaves from the adapter's address. Read back from a real
// connection through a real adapter; this machine cannot run it, a Windows
// one can: go test ./internal/netroute -run Windows.
func TestTheWindowsSocketIsBoundToTheAdapter(t *testing.T) {
	var real Adapter
	all, _ := systemAdapters()
	for _, a := range all {
		if a.IPv4 != nil {
			real = a
			break
		}
	}
	if real.Name == "" {
		t.Skip("no active adapter with an IPv4 address")
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(real.IPv4.String(), "0"))
	if err != nil {
		t.Skipf("cannot listen on %v: %v", real.IPv4, err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	conn, err := dialThrough(context.Background(), real, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("through %s: %v", real.Name, err)
	}
	defer conn.Close()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int32
	var gerr error
	raw.Control(func(fd uintptr) {
		size := int32(unsafe.Sizeof(got))
		gerr = syscall.Getsockopt(syscall.Handle(fd), syscall.IPPROTO_IP, ipUnicastIF,
			(*byte)(unsafe.Pointer(&got)), &size)
	})
	if gerr != nil {
		t.Fatal(gerr)
	}
	if uint32(got) != htonl(uint32(real.Index)) {
		t.Errorf("IP_UNICAST_IF = %#x, want %s's index %d in network order (%#x)",
			uint32(got), real.Name, real.Index, htonl(uint32(real.Index)))
	}
	if local := conn.LocalAddr().(*net.TCPAddr).IP; !local.Equal(real.IPv4) {
		t.Errorf("connected from %v, want %v", local, real.IPv4)
	}
}
