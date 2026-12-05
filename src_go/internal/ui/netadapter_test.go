package ui

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/netcheck"
	"github.com/dennis2lee/live-translation/src_go/internal/netroute"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

// twoAdapters is a PC with a wired and a wireless connection, the system's
// route going through the wireless one.
func twoAdapters(t *testing.T) {
	t.Helper()
	l, r, f := listAdapters, routeAdapter, findAdapter
	t.Cleanup(func() {
		listAdapters, routeAdapter, findAdapter = l, r, f
		netroute.Default.Use(netroute.SystemDefault)
	})
	adapters := []netroute.Adapter{
		{Name: "Ethernet", Label: "Ethernet — 10.0.0.5", Index: 2, IPv4: net.ParseIP("10.0.0.5")},
		{Name: "Wi-Fi", Label: "Wi-Fi — 192.168.1.81", Index: 3, IPv4: net.ParseIP("192.168.1.81")},
	}
	listAdapters = func() []netroute.Adapter { return adapters }
	routeAdapter = func() string { return "Wi-Fi" }
	findAdapter = func(name string) (netroute.Adapter, bool) {
		for _, a := range adapters {
			if a.Name == name {
				return a, true
			}
		}
		return netroute.Adapter{}, false
	}
}

func TestTheAdapterListStartsWithTheSystemsRoute(t *testing.T) {
	adapters := []netroute.Adapter{
		{Name: "Ethernet", Label: "Ethernet — 10.0.0.5"},
		{Name: "Wi-Fi", Label: "Wi-Fi — 192.168.1.81"},
	}
	names, labels := adapterChoices("", adapters, "Wi-Fi")
	if strings.Join(labels, "|") != "System default (Wi-Fi)|Ethernet — 10.0.0.5|Wi-Fi — 192.168.1.81" {
		t.Errorf("labels %q", labels)
	}
	if strings.Join(names, "|") != "|Ethernet|Wi-Fi" {
		t.Errorf("names %q", names)
	}
	if _, labels := adapterChoices("", adapters, ""); labels[0] != "System default" {
		t.Errorf("with no route known: %q", labels[0])
	}
}

// A saved adapter that is unplugged now is kept and marked, so opening
// Preferences and pressing Apply does not quietly drop the choice.
func TestASavedAdapterThatIsNotConnectedIsKept(t *testing.T) {
	names, labels := adapterChoices("USB Ethernet", []netroute.Adapter{{Name: "Wi-Fi", Label: "Wi-Fi — 1.2.3.4"}}, "Wi-Fi")
	last := len(names) - 1
	if names[last] != "USB Ethernet" || labels[last] != "USB Ethernet — not connected" {
		t.Errorf("names %q labels %q", names, labels)
	}
}

// Picked in Preferences and applied, the adapter is saved and every
// connection from then on goes through it.
func TestApplyingAnAdapterRoutesTheConnections(t *testing.T) {
	twoAdapters(t)
	w := newTestWindow(t)
	p := openPrefs(t, w)
	if p.adapterSelect.SelectedIndex() != 0 {
		t.Fatalf("a fresh install starts on %q", p.adapterSelect.Selected)
	}
	p.adapterSelect.SetSelectedIndex(1)
	p.apply()
	if w.settings.NetworkAdapter != "Ethernet" {
		t.Errorf("saved %q", w.settings.NetworkAdapter)
	}
	if netroute.Default.Chosen() != "Ethernet" {
		t.Errorf("connections go through %q", netroute.Default.Chosen())
	}

	p = openPrefs(t, w)
	if p.adapterSelect.Selected != "Ethernet — 10.0.0.5" {
		t.Errorf("reopened on %q", p.adapterSelect.Selected)
	}
	p.adapterSelect.SetSelectedIndex(0)
	p.apply()
	if w.settings.NetworkAdapter != "" || netroute.Default.Chosen() != "" {
		t.Errorf("back to the system's route: saved %q, routing %q",
			w.settings.NetworkAdapter, netroute.Default.Chosen())
	}
}

// An adapter chosen elsewhere while Preferences is open is shown there, and
// Apply keeps it.
func TestAnAdapterChangedWhilePreferencesIsOpenIsKept(t *testing.T) {
	twoAdapters(t)
	w := newTestWindow(t)
	p := openLivePrefs(t, w)
	w.update(func(s *config.Settings) { s.NetworkAdapter = "Wi-Fi" })
	if p.selectedAdapter() != "Wi-Fi" {
		t.Errorf("the dialog shows %q", p.selectedAdapter())
	}
	p.apply()
	if w.settings.NetworkAdapter != "Wi-Fi" {
		t.Errorf("Apply put back %q", w.settings.NetworkAdapter)
	}
}

// The test measures the adapter picked in the dialog, applied or not — it is
// how someone chooses between them — and says which one it measured.
func TestTheNetworkTestUsesTheAdapterPicked(t *testing.T) {
	twoAdapters(t)
	got := "unset"
	var dial netcheck.DialFunc
	r := runNetCheck
	t.Cleanup(func() { runNetCheck = r })
	runNetCheck = func(_ string, d netcheck.DialFunc, adapter string) netcheck.Report {
		got, dial = adapter, d
		return netcheck.Report{}
	}
	w := newTestWindow(t)
	p := openPrefs(t, w)
	p.adapterSelect.SetSelectedIndex(1)
	p.runNetworkTest()
	p.netTests.Wait()
	if got != "Ethernet" {
		t.Errorf("the test measured %q, want the adapter picked", got)
	}
	if !dialsThrough(dial, "Ethernet") {
		t.Error("the test's connections do not go through the adapter picked")
	}
	if !strings.HasPrefix(p.netDetail.Text, "Through Ethernet — 10.0.0.5") {
		t.Errorf("the result does not say which adapter it measured: %q", p.netDetail.Text)
	}
	if w.settings.NetworkAdapter != "" {
		t.Error("running the test applied the adapter")
	}
}

// Test Key goes out through the adapter picked on the same tab, and says so.
func TestTestKeyUsesTheAdapterPicked(t *testing.T) {
	twoAdapters(t)
	type call struct {
		dial translator.Dial
	}
	calls := make(chan call, 1)
	old := testKeyVia
	t.Cleanup(func() { testKeyVia = old })
	testKeyVia = func(_, _ string, d translator.Dial) error { calls <- call{d}; return nil }

	w := newTestWindow(t)
	p := openPrefs(t, w)
	p.apiKey.SetText("AIza-typed")
	p.adapterSelect.SetSelectedIndex(1)
	p.testKey()
	select {
	case c := <-calls:
		if !dialsThrough(netcheck.DialFunc(c.dial), "Ethernet") {
			t.Error("the key test does not go through the adapter picked")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the key was never tested")
	}
	p.keyTests.Wait()
	if !strings.Contains(p.keyStatus.Text, "Key accepted (through Ethernet)") {
		t.Errorf("the result does not say which adapter it went through: %q", p.keyStatus.Text)
	}
}

// Neither test runs through an adapter that is not connected: each says so,
// rather than measuring the system's route under the adapter's name.
func TestTheTestsRefuseAnAdapterThatIsNotConnected(t *testing.T) {
	twoAdapters(t)
	ran := false
	r, k := runNetCheck, testKeyVia
	t.Cleanup(func() { runNetCheck, testKeyVia = r, k })
	runNetCheck = func(string, netcheck.DialFunc, string) netcheck.Report { ran = true; return netcheck.Report{} }
	testKeyVia = func(string, string, translator.Dial) error { ran = true; return nil }

	w := newTestWindowWith(t, func(s *config.Settings) { s.NetworkAdapter = "USB Ethernet" })
	p := openPrefs(t, w)
	if p.selectedAdapter() != "USB Ethernet" {
		t.Fatalf("setup: the dialog opened on %q", p.selectedAdapter())
	}
	p.runNetworkTest()
	p.netTests.Wait()
	p.apiKey.SetText("AIza-typed")
	p.testKey()
	if ran {
		t.Error("a test ran through an adapter that is not connected")
	}
	for _, text := range []string{p.netResult.Text, p.keyStatus.Text} {
		if !strings.Contains(text, "USB Ethernet is not connected") {
			t.Errorf("said %q", text)
		}
	}
}

// dialsThrough reports whether dial goes through the named adapter rather
// than the route already applied: netroute does not know the test's fake
// adapters, so a dial through one fails at once with its name, where the
// applied route would try the network.
func dialsThrough(dial netcheck.DialFunc, name string) bool {
	if dial == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	conn, err := dial(ctx, "tcp", "192.0.2.1:9") // TEST-NET-1: never answers
	if conn != nil {
		conn.Close()
	}
	return err != nil && strings.Contains(err.Error(), name+" is not connected")
}

// A session started with the chosen adapter missing says so on screen; it
// goes ahead on the system's route.
func TestAMissingAdapterIsSaidWhenASessionStarts(t *testing.T) {
	twoAdapters(t)
	w := newTestWindow(t)
	w.settings.NetworkAdapter = "USB Ethernet"
	w.noteNetworkAdapter()
	if !strings.Contains(w.notice, "USB Ethernet unavailable") {
		t.Errorf("notice %q", w.notice)
	}

	w.notice = ""
	w.settings.NetworkAdapter = "Ethernet"
	w.noteNetworkAdapter()
	if w.notice != "" {
		t.Errorf("a present adapter was reported: %q", w.notice)
	}
	w.settings.NetworkAdapter = ""
	w.noteNetworkAdapter()
	if w.notice != "" {
		t.Errorf("the system's route was reported: %q", w.notice)
	}
}

// A change of adapter during a session reopens the session through it, so
// the change is not left waiting for the next handover.
func TestChangingTheAdapterRoutesARunningSession(t *testing.T) {
	twoAdapters(t)
	w := newTestWindow(t)
	old := w.settings
	next := w.settings
	next.NetworkAdapter = "Ethernet"
	if !sessionNeedsRestart(old, next) {
		t.Error("a new adapter would wait for the next handover")
	}
	w.applySettings(next)
	if netroute.Default.Chosen() != "Ethernet" {
		t.Errorf("routing %q after the change", netroute.Default.Chosen())
	}
}

// The adapter saved last time is the one used from the start, before
// Preferences is ever opened.
func TestTheSavedAdapterIsUsedFromTheStart(t *testing.T) {
	twoAdapters(t)
	newTestWindowWith(t, func(s *config.Settings) { s.NetworkAdapter = "Ethernet" })
	if netroute.Default.Chosen() != "Ethernet" {
		t.Errorf("a new window routes through %q", netroute.Default.Chosen())
	}
}

// An adapter lost mid-session — a reconnect falling back — is said on
// screen, not only in the log.
func TestAnAdapterLostMidSessionIsSaid(t *testing.T) {
	w := newTestWindow(t)
	w.adapterLost("Ethernet 2")
	if !strings.Contains(w.notice, "Ethernet 2 unavailable") {
		t.Errorf("notice %q", w.notice)
	}
}

// The window is what netroute tells: a dial falling back mid-session puts the
// notice on screen with no help from the test.
func TestTheWindowHearsOfALostAdapter(t *testing.T) {
	w := newTestWindow(t)
	t.Cleanup(func() { netroute.Default.Use(netroute.SystemDefault) })
	netroute.Default.Use("An Adapter This Machine Has Not Got")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if conn, err := netroute.Default.DialContext(ctx, "tcp", "192.0.2.1:9"); err == nil {
		conn.Close()
	}
	if !strings.Contains(w.notice, "An Adapter This Machine Has Not Got unavailable") {
		t.Errorf("notice %q", w.notice)
	}
}
