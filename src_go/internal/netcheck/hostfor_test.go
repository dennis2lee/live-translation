package netcheck

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The round trip that matters is to the server the chosen provider's
// sessions connect to.
func TestHostForFollowsTheProvider(t *testing.T) {
	if HostFor("openai") != OpenAIHost || HostFor("gemini") != LiveAPIHost || HostFor("") != LiveAPIHost {
		t.Errorf("openai %q, gemini %q, empty %q", HostFor("openai"), HostFor("gemini"), HostFor(""))
	}
}

// OpenAI's audio is 24 kHz base64 in JSON: twice Gemini's upload. A link
// that carries Gemini comfortably can be too slow for it.
func TestTheUploadVerdictFollowsTheProvider(t *testing.T) {
	up := Throughput{BytesMoved: 400 * 1000 / 8, Seconds: 1} // 400 kbit/s
	lat := Latency{Host: "x", SamplesMS: []float64{20, 20, 20}}
	gemini := Report{Latency: lat, Upload: up, Download: up, NeedKbps: KbpsFor("gemini")}
	openai := Report{Latency: lat, Upload: up, Download: up, NeedKbps: KbpsFor("openai")}
	if strings.HasPrefix(gemini.Verdict(), "Too slow") {
		t.Errorf("400 kbit/s judged too slow for Gemini: %q", gemini.Verdict())
	}
	if !strings.HasPrefix(openai.Verdict(), "Too slow") {
		t.Errorf("400 kbit/s judged enough for OpenAI: %q", openai.Verdict())
	}
}

// RunFor measures the round trip to the chosen provider's server and judges
// the upload by that provider's rate. Either half going back to Gemini's
// silently undoes the other provider's check.
func TestRunForWiresTheProvider(t *testing.T) {
	var host string
	ml, mu, md := measureLatency, measureUpload, measureDownload
	t.Cleanup(func() { measureLatency, measureUpload, measureDownload = ml, mu, md })
	measureLatency = func(_ DialFunc, h string, _, _ int, _ time.Duration) Latency {
		host = h
		return Latency{Host: h, SamplesMS: []float64{20, 20, 20}}
	}
	// 1.5 Mbit/s: comfortable for Gemini (4 × 256), only enough for OpenAI
	// (4 × 512).
	tp := func(DialFunc, string, int, time.Duration) Throughput {
		return Throughput{BytesMoved: 1500 * 1000 / 8, Seconds: 1}
	}
	measureUpload, measureDownload = tp, tp

	g := RunFor("gemini")
	if host != LiveAPIHost || g.NeedKbps != 256 || strings.HasPrefix(g.Verdict(), "Enough") {
		t.Errorf("gemini: host %q, need %.0f, verdict %q", host, g.NeedKbps, g.Verdict())
	}
	o := RunFor("openai")
	if host != OpenAIHost || o.NeedKbps != 512 || !strings.HasPrefix(o.Verdict(), "Enough for one session") {
		t.Errorf("openai: host %q, need %.0f, verdict %q", host, o.NeedKbps, o.Verdict())
	}
}

// The test measures the adapter it is given — the one picked in Preferences,
// not yet applied — in all three of its measurements.
func TestRunViaDialsThroughTheAdapterGiven(t *testing.T) {
	ml, mu, md := measureLatency, measureUpload, measureDownload
	t.Cleanup(func() { measureLatency, measureUpload, measureDownload = ml, mu, md })
	given := 0
	mine := DialFunc(func(context.Context, string, string) (net.Conn, error) { return nil, nil })
	same := func(d DialFunc) bool {
		return d != nil && fmt.Sprintf("%p", d) == fmt.Sprintf("%p", mine)
	}
	measureLatency = func(d DialFunc, h string, _, _ int, _ time.Duration) Latency {
		if same(d) {
			given++
		}
		return Latency{Host: h}
	}
	tp := func(d DialFunc, _ string, _ int, _ time.Duration) Throughput {
		if same(d) {
			given++
		}
		return Throughput{}
	}
	measureUpload, measureDownload = tp, tp
	RunVia("gemini", mine, "Ethernet")
	if given != 3 {
		t.Errorf("%d of 3 measurements went through the adapter given", given)
	}
}

// The latency handshakes go through the dial given, not around it.
func TestLatencyIsMeasuredThroughTheDialGiven(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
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
	calls := 0
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		calls++
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(port)
	l := MeasureLatencyVia(dial, "127.0.0.1", p, 3, time.Second)
	if calls != 3 || len(l.SamplesMS) != 3 {
		t.Errorf("%d dials, %d samples; want 3 and 3 (%s)", calls, len(l.SamplesMS), l.Err)
	}
}

// Download and upload go through the dial given too — they are most of what
// the test measures.
func TestThroughputIsMeasuredThroughTheDialGiven(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Write(make([]byte, 1024))
	}))
	defer srv.Close()
	var mu sync.Mutex
	calls := 0
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}
	if f := MeasureDownloadVia(dial, srv.URL, 1024, time.Second); f.Err != "" {
		t.Fatalf("download: %s", f.Err)
	}
	if f := MeasureUploadVia(dial, srv.URL, 1024, time.Second); f.Err != "" {
		t.Fatalf("upload: %s", f.Err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 {
		t.Errorf("%d connections through the dial given, want one each way", calls)
	}
}

// The download is timed from the connection, not from the dial: its figure is
// the transfer, as it was when it rode the upload's pooled connection.
func TestTheDownloadIsTimedFromTheConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 1024))
	}))
	defer srv.Close()
	slow := func(ctx context.Context, network, address string) (net.Conn, error) {
		time.Sleep(300 * time.Millisecond)
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}
	f := MeasureDownloadVia(slow, srv.URL, 1024, 5*time.Second)
	if f.Err != "" {
		t.Fatal(f.Err)
	}
	if f.Seconds >= 0.3 {
		t.Errorf("download timed at %.2f s — the 0.3 s dial counted", f.Seconds)
	}
}
