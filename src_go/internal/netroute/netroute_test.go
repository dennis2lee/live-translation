package netroute

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// withAdapters replaces the system's adapter table for one test.
func withAdapters(t *testing.T, adapters []Adapter, ports map[string]string) {
	t.Helper()
	l, p := lookup, portNames
	t.Cleanup(func() { lookup, portNames = l, p })
	lookup = func() ([]Adapter, error) { return adapters, nil }
	portNames = func() map[string]string { return ports }
}

func TestListShowsOnlyAdaptersThatCanCarryAConnection(t *testing.T) {
	withAdapters(t, []Adapter{
		{Name: "Wi-Fi", Index: 3, IPv4: net.ParseIP("192.168.1.81").To4()},
		{Name: "Bluetooth Network Connection", Index: 7}, // up, no address
		{Name: "Ethernet", Index: 2, IPv4: net.ParseIP("10.0.0.5").To4(), IPv6: net.ParseIP("2001:db8::5")},
		{Name: "tether", Index: 9, IPv6: net.ParseIP("2001:db8::9")},
	}, nil)
	got := List()
	var labels []string
	for _, a := range got {
		labels = append(labels, a.Label)
	}
	want := []string{"Ethernet — 10.0.0.5", "Wi-Fi — 192.168.1.81", "tether — 2001:db8::9"}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Errorf("labels %q, want %q", labels, want)
	}
}

// On macOS en0 and en1 mean nothing to most people; System Settings' names do.
func TestMacAdaptersAreNamedLikeSystemSettings(t *testing.T) {
	withAdapters(t, []Adapter{
		{Name: "en1", Index: 5, IPv4: net.ParseIP("192.168.1.81").To4()},
	}, map[string]string{"en1": "Wi-Fi"})
	if got := List()[0].Label; got != "Wi-Fi (en1) — 192.168.1.81" {
		t.Errorf("label %q", got)
	}
}

// testNet is TEST-NET-1: an address that never answers, so a dial to it
// shows which path it took without reaching anything.
const testNet = "192.0.2.1:9"

// dialBriefly dials address and gives up quickly; the error is the point.
func dialBriefly(dial func(context.Context, string, string) (net.Conn, error), address string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	conn, err := dial(ctx, "tcp", address)
	if conn != nil {
		conn.Close()
	}
	return err
}

// A chosen adapter that is not there — unplugged, switched off — is no reason
// to have no captions: the system's route is used, and the log and the
// screen are told once.
func TestAMissingAdapterFallsBackToTheSystemRoute(t *testing.T) {
	withAdapters(t, nil, nil)
	r := New()
	var told []string
	r.OnMissing(func(name string) { told = append(told, name) })
	r.Use("Ethernet 2")
	for range 3 {
		if err := dialBriefly(r.DialContext, testNet); err != nil && strings.Contains(err.Error(), "Ethernet 2") {
			t.Fatalf("a missing adapter stopped the connection: %v", err)
		}
	}
	if r.warned != "Ethernet 2" || len(told) != 1 {
		t.Errorf("the fallback was noted as %q and told %d times, want once", r.warned, len(told))
	}
}

// An adapter that comes back and drops again is reported again.
func TestALostAdapterIsReportedEachTimeItGoes(t *testing.T) {
	lo := loopbackAdapter(t)
	withAdapters(t, nil, nil)
	r := New()
	var told int
	r.OnMissing(func(string) { told++ })
	r.Use(lo.Name)
	dialBriefly(r.DialContext, testNet)
	r.found(lo.Name) // a dial through it succeeded
	dialBriefly(r.DialContext, testNet)
	if told != 2 {
		t.Errorf("told %d times, want each loss told", told)
	}
}

// A destination on this machine — a local proxy — is reached the ordinary
// way, whatever adapter is chosen: pinned to an outside adapter, Windows
// refuses it.
func TestThisMachineIsReachedDirectly(t *testing.T) {
	withAdapters(t, nil, nil)
	ln := listen(t)
	r := New()
	r.Use("Ethernet 2")
	conn, err := r.DialContext(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if r.warned != "" {
		t.Errorf("a loopback connection looked for the adapter (%q)", r.warned)
	}
	for _, a := range []string{"127.0.0.1:1", "[::1]:1", "localhost:1", "LOCALHOST:1"} {
		if !loopback(a) {
			t.Errorf("%s not taken for this machine", a)
		}
	}
	if loopback("192.0.2.1:9") || loopback("generativelanguage.googleapis.com:443") {
		t.Error("an outside address taken for this machine")
	}
}

// With an adapter present, the connection comes from its address.
func TestTheChosenAdapterIsTheOneUsed(t *testing.T) {
	lo := loopbackAdapter(t)
	ln := listen(t)
	conn, err := dialThrough(context.Background(), lo, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("through %s: %v", lo.Name, err)
	}
	defer conn.Close()
	local := conn.LocalAddr().(*net.TCPAddr).IP
	if !local.Equal(lo.IPv4) {
		t.Errorf("connected from %v, want %v", local, lo.IPv4)
	}
}

// The tests in Preferences try the adapter picked there, before it is
// applied: DialerFor ignores what is chosen, and does not fall back — a test
// of an adapter that is not there must not measure another one.
func TestDialerForUsesTheAdapterNamed(t *testing.T) {
	withAdapters(t, nil, nil)
	r := New()
	r.Use(SystemDefault)
	err := dialBriefly(r.DialerFor("Ethernet 2"), testNet)
	if err == nil || !strings.Contains(err.Error(), "Ethernet 2 is not connected") {
		t.Errorf("err = %v, want the missing adapter named", err)
	}
	if r.warned != "" {
		t.Errorf("a test's dial set the session's warning (%q)", r.warned)
	}
	// System default is the system's route, whatever is chosen.
	r.Use("Ethernet 2")
	if err := dialBriefly(r.DialerFor(SystemDefault), testNet); err != nil && strings.Contains(err.Error(), "Ethernet 2") {
		t.Errorf("System default went near the chosen adapter: %v", err)
	}
}

// An adapter with no address of the family the host resolves to says so,
// rather than trying the other family through another route.
func TestAnAdapterWithoutTheFamilySaysSo(t *testing.T) {
	lo := loopbackAdapter(t)
	_, err := dialThrough(context.Background(), lo, "tcp", "[::1]:9")
	if err == nil || !strings.Contains(err.Error(), "has no address of the kind") {
		t.Errorf("err = %v", err)
	}
}

// Install reaches both ways the application connects: the Gemini SDK's
// websocket dialer and the HTTP transport.
func TestInstallReachesTheSDKAndHTTP(t *testing.T) {
	ws := websocket.DefaultDialer.NetDialContext
	tr := http.DefaultTransport.(*http.Transport).DialContext
	t.Cleanup(func() {
		websocket.DefaultDialer.NetDialContext = ws
		http.DefaultTransport.(*http.Transport).DialContext = tr
	})
	websocket.DefaultDialer.NetDialContext = nil
	http.DefaultTransport.(*http.Transport).DialContext = nil
	Install()
	router := fmt.Sprintf("%p", Default.DialContext)
	if websocket.DefaultDialer.NetDialContext == nil || http.DefaultTransport.(*http.Transport).DialContext == nil ||
		fmt.Sprintf("%p", websocket.DefaultDialer.NetDialContext) != router ||
		fmt.Sprintf("%p", http.DefaultTransport.(*http.Transport).DialContext) != router {
		t.Error("Install left a way to connect around the chosen adapter")
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln
}

// loopbackAdapter is the loopback interface as an Adapter. systemAdapters
// leaves it out — nobody routes a session through it — but it is the one
// adapter every machine has to bind to in a test.
func loopbackAdapter(t *testing.T) Adapter {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 && ifc.Flags&net.FlagUp != 0 {
			return Adapter{Name: ifc.Name, Index: ifc.Index, IPv4: net.ParseIP("127.0.0.1").To4()}
		}
	}
	t.Skip("no loopback interface")
	return Adapter{}
}

// A caller that asks for one family gets that family only, even when the
// adapter and the host both have the other.
func TestAnAskedForFamilyIsKept(t *testing.T) {
	lo := loopbackAdapter(t)
	lo.IPv6 = net.ParseIP("::1")
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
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
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	conn, err := dialThrough(context.Background(), lo, "tcp4", net.JoinHostPort("localhost", port))
	if err == nil {
		conn.Close()
		t.Errorf("tcp4 reached %v", conn.RemoteAddr())
	}
	conn, err = dialThrough(context.Background(), lo, "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		t.Fatalf("tcp did not fall through to IPv6: %v", err)
	}
	conn.Close()
}

// "System default (Wi-Fi)" names the adapter the route goes out through by
// its friendly name where the system has one.
func TestTheRouteIsNamedLikeTheList(t *testing.T) {
	all, err := systemAdapters()
	if err != nil || len(all) == 0 {
		t.Skip("no active adapter")
	}
	ports := map[string]string{}
	for _, a := range all {
		ports[a.Name] = "Friendly " + a.Name
	}
	withAdapters(t, all, ports)
	got := RouteAdapter()
	if got == "" {
		t.Skip("no route out of this machine")
	}
	if !strings.HasPrefix(got, "Friendly ") {
		t.Errorf("route named %q, want the friendly name", got)
	}
	withAdapters(t, all, nil)
	if got := RouteAdapter(); strings.HasPrefix(got, "Friendly ") || got == "" {
		t.Errorf("with no friendly names the route is %q", got)
	}
}
