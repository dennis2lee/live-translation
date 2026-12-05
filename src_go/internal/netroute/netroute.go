// Package netroute sends the application's connections out through one chosen
// network adapter, when the user has chosen one.
//
// A PC with several active adapters — wired and Wi-Fi, a USB tether, a VPN —
// sends everything by the system's route, which may not be the link the user
// trusts for a live session. Choosing an adapter here binds every connection
// the application opens to it: the live session to the translation service,
// the key test, the network test and the model download.
//
// # How a connection is bound
//
// Twice over, because the platforms honour different things. The socket is
// bound to the adapter's own address, which on Windows (the strong host model)
// is enough to choose the interface; and the interface itself is named on the
// socket — IP_UNICAST_IF on Windows, IP_BOUND_IF on macOS, SO_BINDTODEVICE on
// Linux — which on macOS is what actually scopes the route. Name resolution
// stays with the system.
//
// An adapter that is not there — unplugged, renamed, switched off — is not a
// reason to have no captions: connections then take the system's route, and
// the first one to do so says so in the log. The window says so on screen
// when a session starts.
package netroute

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// SystemDefault is the setting's value for "whatever route the system picks".
const SystemDefault = ""

// attemptTimeout bounds each address tried, so a black-holed address does not
// use up the whole handshake budget.
const attemptTimeout = 6 * time.Second

// attemptsPerFamily is how many of a host's addresses of one family are
// tried. Two is a second chance, and with both families four attempts at
// attemptTimeout still end inside a session's 30 s to connect.
const attemptsPerFamily = 2

// Adapter is a network adapter a connection can be sent through.
type Adapter struct {
	// Name is the system's name for it — "Ethernet", "Wi-Fi", "이더넷 2" on
	// Windows; en0, en1 on macOS — and what the setting stores.
	Name string
	// Label is Name made readable: macOS's hardware port, and the address.
	Label string
	Index int
	// IPv4 and IPv6 are the addresses a connection can come from; IPv6 is
	// global only, never link-local.
	IPv4, IPv6 net.IP
	// all is every usable address, for telling which adapter an address
	// belongs to — an adapter often has several IPv6 addresses.
	all []net.IP
}

// Has reports whether ip is one of the adapter's addresses.
func (a Adapter) Has(ip net.IP) bool {
	for _, own := range a.all {
		if own.Equal(ip) {
			return true
		}
	}
	return ip != nil && (ip.Equal(a.IPv4) || ip.Equal(a.IPv6))
}

// lookup is the system's adapter table, a variable so tests can supply one.
var lookup = systemAdapters

// portNames maps an adapter name to a friendlier one where the system has it.
var portNames = hardwarePortNames

// List returns the adapters a connection can go out through: up, running, not
// loopback, with an address that is not link-local. Sorted by label.
func List() []Adapter {
	all, err := lookup()
	if err != nil {
		slog.Warn("could not list the network adapters", "err", err)
		return nil
	}
	names := portNames()
	var out []Adapter
	for _, a := range all {
		if a.IPv4 == nil && a.IPv6 == nil {
			continue
		}
		a.Label = label(a, names[a.Name])
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Label < out[j].Label })
	return out
}

func label(a Adapter, port string) string {
	name := a.Name
	if port != "" && port != a.Name {
		name = port + " (" + a.Name + ")"
	}
	switch {
	case a.IPv4 != nil:
		return name + " — " + a.IPv4.String()
	case a.IPv6 != nil:
		return name + " — " + a.IPv6.String()
	}
	return name
}

// Find returns the named adapter if it is up and has an address.
func Find(name string) (Adapter, bool) {
	if name == SystemDefault {
		return Adapter{}, false
	}
	all, err := lookup()
	if err != nil {
		return Adapter{}, false
	}
	for _, a := range all {
		if a.Name == name && (a.IPv4 != nil || a.IPv6 != nil) {
			return a, true
		}
	}
	return Adapter{}, false
}

// systemAdapters reads the adapter table: every interface that is up and
// running and not loopback, with its first usable address of each family.
func systemAdapters() ([]Adapter, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []Adapter
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagRunning == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		a := Adapter{Name: ifc.Name, Index: ifc.Index}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP
			switch {
			case ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified():
			case ip.To4() != nil:
				a.all = append(a.all, ip.To4())
				if a.IPv4 == nil {
					a.IPv4 = ip.To4()
				}
			case ip.IsGlobalUnicast():
				a.all = append(a.all, ip)
				// A unique-local address (fc00::/7) cannot reach the
				// service; take one only if nothing better turns up.
				if a.IPv6 == nil || (a.IPv6.IsPrivate() && !ip.IsPrivate()) {
					a.IPv6 = ip
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// Router holds the chosen adapter and dials through it. The application uses
// the one Default router; tests make their own.
type Router struct {
	adapter atomic.Pointer[string]
	// base dials when no adapter is chosen, or the chosen one is missing.
	base net.Dialer
	// warned is the adapter last reported missing, so a session's every
	// reconnect does not log it again.
	warnMu sync.Mutex
	warned string
	// onMissing is told when a dial first falls back for a missing adapter,
	// so the screen can say so mid-session too. Called on the dialling
	// goroutine.
	onMissing atomic.Pointer[func(name string)]
}

// Default is the router the whole application dials through once Install has
// run.
var Default = New()

// New returns a router that uses the system's route until told otherwise.
func New() *Router {
	r := &Router{base: net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}}
	r.Use(SystemDefault)
	return r
}

// Use chooses the adapter by name; SystemDefault goes back to the system's
// route. Safe from any goroutine; connections already open are not moved.
func (r *Router) Use(name string) {
	r.adapter.Store(&name)
	r.warnMu.Lock()
	r.warned = ""
	r.warnMu.Unlock()
}

// OnMissing sets what is told when a connection first falls back to the
// system's route because the chosen adapter is missing; nil for nothing.
func (r *Router) OnMissing(f func(name string)) {
	if f == nil {
		r.onMissing.Store(nil)
		return
	}
	r.onMissing.Store(&f)
}

// Chosen is the adapter name in force.
func (r *Router) Chosen() string { return *r.adapter.Load() }

// DialContext opens a connection through the chosen adapter, or by the
// system's route when none is chosen or the chosen one is not there.
func (r *Router) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return r.dial(ctx, r.Chosen(), network, address)
}

// DialerFor dials through the named adapter whatever is chosen — for the
// tests in Preferences, which try the adapter picked there before it is
// applied. Unlike a session's dial it does not fall back: a test of an
// adapter that is not connected must not quietly measure another one.
func (r *Router) DialerFor(name string) func(ctx context.Context, network, address string) (net.Conn, error) {
	// The adapter is looked up once per dial and the dial goes through what
	// was found: looked up again, it could be gone the second time, and the
	// test would measure the system's route under the adapter's name.
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if direct(name, network, address) {
			return r.base.DialContext(ctx, network, address)
		}
		a, ok := Find(name)
		if !ok {
			return nil, fmt.Errorf("%s is not connected", name)
		}
		conn, err := dialThrough(ctx, a, network, address)
		if err != nil {
			return nil, fmt.Errorf("through %s: %w", name, err)
		}
		return conn, nil
	}
}

// direct reports whether a dial to address takes the system's route whatever
// adapter is named. A destination on this machine — a local proxy or VPN
// client, say — is reached the ordinary way: pinned to an outside adapter,
// Windows would refuse it.
func direct(name, network, address string) bool {
	return name == SystemDefault || !strings.HasPrefix(network, "tcp") || loopback(address)
}

func (r *Router) dial(ctx context.Context, name, network, address string) (net.Conn, error) {
	if direct(name, network, address) {
		return r.base.DialContext(ctx, network, address)
	}
	a, ok := Find(name)
	if !ok {
		r.warnMissing(name)
		return r.base.DialContext(ctx, network, address)
	}
	conn, err := dialThrough(ctx, a, network, address)
	if err != nil {
		return nil, fmt.Errorf("through %s: %w", name, err)
	}
	r.found(name)
	slog.Debug("connected through the chosen network adapter",
		"adapter", name, "local", conn.LocalAddr().String(), "remote", conn.RemoteAddr().String())
	return conn, nil
}

// loopback reports whether address is on this machine.
func loopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (r *Router) warnMissing(name string) {
	r.warnMu.Lock()
	if r.warned == name {
		r.warnMu.Unlock()
		return
	}
	r.warned = name
	r.warnMu.Unlock()
	slog.Warn("the chosen network adapter is not available — using the system's route",
		"adapter", name)
	if f := r.onMissing.Load(); f != nil {
		(*f)(name)
	}
}

// found re-arms the warning once the adapter carries a connection again, so
// an adapter that drops a second time is reported a second time.
func (r *Router) found(name string) {
	r.warnMu.Lock()
	defer r.warnMu.Unlock()
	if r.warned == name {
		r.warned = ""
		slog.Info("the chosen network adapter is back", "adapter", name)
	}
}

// dialThrough connects to address from adapter a: each of the host's
// addresses that a has a local address of the same family for, IPv4 first.
func dialThrough(ctx context.Context, a Adapter, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}

	type target struct {
		remote, local net.IP
		family        string
	}
	var targets []target
	for _, want := range []string{"tcp4", "tcp6"} {
		if network != "tcp" && network != want {
			continue
		}
		local := a.IPv4
		if want == "tcp6" {
			local = a.IPv6
		}
		if local == nil {
			continue
		}
		n := 0
		for _, ip := range ips {
			if (ip.IP.To4() != nil) == (want == "tcp4") && n < attemptsPerFamily {
				targets = append(targets, target{ip.IP, local, want})
				n++
			}
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%s has no address of the kind %s resolves to", a.Name, host)
	}

	var errs []error
	for _, t := range targets {
		d := net.Dialer{
			LocalAddr: &net.TCPAddr{IP: t.local},
			KeepAlive: 30 * time.Second,
			Control:   bindControl(a.Index, a.Name),
		}
		// Every attempt, the last included: on an adapter with no way out
		// a connect hangs until the system gives up, and four of them must
		// still end inside a session's 30 s to connect.
		d.Timeout = attemptTimeout
		conn, err := d.DialContext(ctx, t.family, net.JoinHostPort(t.remote.String(), port))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}

// Install sends every connection the application makes through Default: the
// Gemini SDK's live session (gorilla's DefaultDialer), and anything on
// http.DefaultTransport — the key test, the network test, the model download.
// Call once, before anything dials. The OpenAI session builds its own dialer
// and takes Default.DialContext there.
func Install() {
	websocket.DefaultDialer.NetDialContext = Default.DialContext
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.DialContext = Default.DialContext
	}
}

// CloseIdleConnections drops the connections http.DefaultTransport keeps
// open, so the next request is dialled afresh — through a newly chosen
// adapter, not the one the pooled connection was opened on.
func CloseIdleConnections() {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}

// RouteAdapter names the adapter the system's own route goes out through now,
// for "System default (Wi-Fi)". Nothing is sent: a UDP socket is connected,
// which only chooses a route. "" when it cannot tell.
func RouteAdapter() string {
	for _, probe := range []string{"8.8.8.8:53", "[2001:4860:4860::8888]:53"} {
		conn, err := net.Dial("udp", probe)
		if err != nil {
			continue
		}
		local := conn.LocalAddr().(*net.UDPAddr).IP
		conn.Close()
		all, err := lookup()
		if err != nil {
			return ""
		}
		for _, a := range all {
			if a.Has(local) {
				if port := portNames()[a.Name]; port != "" {
					return port
				}
				return a.Name
			}
		}
	}
	return ""
}
