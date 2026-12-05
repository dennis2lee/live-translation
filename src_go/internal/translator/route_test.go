package translator

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"

	"github.com/dennis2lee/live-translation/src_go/internal/netroute"
)

// The Gemini session reaches the chosen adapter only because the SDK dials
// with gorilla's global DefaultDialer, which netroute.Install points at the
// router. An SDK upgrade that dialled any other way would bypass the adapter
// with every other test still green; this one would fail.
func TestTheGeminiSDKDialsThroughTheDefaultDialer(t *testing.T) {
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

	var mu sync.Mutex
	var dialled []string
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		dialled = append(dialled, address)
		mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, network, address)
	}

	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      "not-a-real-key",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: "http://" + ln.Addr().String() + "/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if s, err := client.Live.Connect(ctx, Model, &genai.LiveConnectConfig{}); err == nil {
		s.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialled) == 0 || dialled[0] != ln.Addr().String() {
		t.Errorf("the SDK did not dial through websocket.DefaultDialer (saw %q)", dialled)
	}
}

// The OpenAI session builds its own dialer; it has to be the router's.
func TestTheOpenAISessionDialsThroughTheRouter(t *testing.T) {
	d := openAIDialer()
	if d.NetDialContext == nil ||
		fmt.Sprintf("%p", d.NetDialContext) != fmt.Sprintf("%p", netroute.Default.DialContext) {
		t.Error("the OpenAI dialer does not go through netroute")
	}
	if d.Proxy != nil {
		t.Error("the OpenAI session now goes through a proxy; it did not before 1.17")
	}
}

// Test Key goes out through the dial it is given — the adapter picked in
// Preferences — for both providers.
func TestTheKeyTestUsesTheDialGiven(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	g, o := KeyTestEndpoint, OpenAIKeyTestEndpoint
	t.Cleanup(func() { KeyTestEndpoint, OpenAIKeyTestEndpoint = g, o })
	KeyTestEndpoint, OpenAIKeyTestEndpoint = srv.URL+"/g", srv.URL+"/o"

	for _, provider := range []string{"gemini", ProviderOpenAI} {
		calls := 0
		dial := func(ctx context.Context, network, address string) (net.Conn, error) {
			calls++
			var d net.Dialer
			return d.DialContext(ctx, network, address)
		}
		if err := TestKeyVia(provider, "a-key", dial); err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if calls == 0 {
			t.Errorf("%s: the key test did not go through the dial given", provider)
		}
	}
	// And a dial that fails is a failed test, not a quiet detour.
	refuse := func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("Ethernet 2 is not connected")
	}
	if err := TestKeyVia("gemini", "a-key", refuse); err == nil {
		t.Error("a key test whose adapter is missing passed")
	}
}
