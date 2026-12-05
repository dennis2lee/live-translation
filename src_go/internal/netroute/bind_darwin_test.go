package netroute

import (
	"context"
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

// The interface is named on the socket itself, not only implied by the source
// address — on macOS the source address alone does not choose the route.
// Read back from a real connection through a real adapter.
func TestTheSocketIsBoundToTheAdapter(t *testing.T) {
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

	r := New()
	r.Use(real.Name)
	conn, err := r.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("through %s: %v", real.Name, err)
	}
	defer conn.Close()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var bound int
	var gerr error
	raw.Control(func(fd uintptr) {
		bound, gerr = unix.GetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF)
	})
	if gerr != nil {
		t.Fatal(gerr)
	}
	if bound != real.Index {
		t.Errorf("IP_BOUND_IF = %d, want %s's index %d", bound, real.Name, real.Index)
	}
	if local := conn.LocalAddr().(*net.TCPAddr).IP; !local.Equal(real.IPv4) {
		t.Errorf("connected from %v, want %v", local, real.IPv4)
	}

	// A connection through the adapter re-arms the missing-adapter warning,
	// so the next loss is reported too.
	r.warned = real.Name
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	again, err := r.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	if r.warned != "" {
		t.Errorf("a connection through %s left the warning spent", real.Name)
	}

	// And with no adapter chosen, nothing is bound.
	r.Use(SystemDefault)
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Close()
		}
	}()
	plain, err := r.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	raw, _ = plain.(*net.TCPConn).SyscallConn()
	raw.Control(func(fd uintptr) {
		bound, gerr = unix.GetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF)
	})
	if gerr == nil && bound != 0 {
		t.Errorf("the system route bound the socket to interface %d", bound)
	}
}

// The source address is the adapter's own, even where the system would pick
// another: a connection to this machine's loopback address, which by the
// system's route leaves from 127.0.0.1, leaves from the adapter's address.
func TestTheConnectionComesFromTheAdaptersAddress(t *testing.T) {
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
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	// dialThrough itself: the router sends this machine's own addresses the
	// ordinary way.
	conn, err := dialThrough(context.Background(), real, "tcp", ln.Addr().String())
	if err != nil {
		t.Skipf("this system does not carry loopback traffic from %s: %v", real.Name, err)
	}
	defer conn.Close()
	if local := conn.LocalAddr().(*net.TCPAddr).IP; !local.Equal(real.IPv4) {
		t.Errorf("connected from %v, want %s's %v", local, real.Name, real.IPv4)
	}
}
