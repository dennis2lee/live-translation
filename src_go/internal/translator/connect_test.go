package translator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"
)

// testGenaiClient is a real SDK client pointed at a local server.
func testGenaiClient(t *testing.T, wsURL string) *genai.Client {
	t.Helper()
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      "not-a-key",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: wsURL},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// connectWithin runs connectGenai and fails the test if it has not returned
// by the deadline.
func connectWithin(t *testing.T, ctx context.Context, client *genai.Client, limit time.Duration) (*genai.Session, error) {
	t.Helper()
	type result struct {
		s   *genai.Session
		err error
	}
	got := make(chan result, 1)
	go func() {
		s, err := connectGenai(ctx, client, SessionConfig{}.build(""))
		got <- result{s, err}
	}()
	select {
	case r := <-got:
		return r.s, r.err
	case <-time.After(limit):
		t.Fatalf("the open had not returned after %v", limit)
		return nil, nil
	}
}

// A server that takes the setup and never answers it held the SDK's Connect
// for as long as the connection lasted: it waits for setupComplete with no
// limit and ignores its context. Ending the context must end the open, and
// close the socket — returning alone would leave it held.
func TestAGeminiOpenEndsWithItsContextDuringTheSetupWait(t *testing.T) {
	up := websocket.Upgrader{}
	serverSawClose := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		if _, _, err := c.ReadMessage(); err != nil { // the setup
			return
		}
		_, _, _ = c.ReadMessage() // never answer; returns when the client closes
		close(serverSawClose)
	}))
	t.Cleanup(srv.Close)
	client := testGenaiClient(t, "ws"+strings.TrimPrefix(srv.URL, "http"))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	s, err := connectWithin(t, ctx, client, 2*time.Second)
	if err == nil || s != nil {
		t.Fatalf("got a session %v, err %v; want the open abandoned", s, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to wrap the context's end", err)
	}
	select {
	case <-serverSawClose:
	case <-time.After(2 * time.Second):
		t.Error("the open returned but its socket was left open")
	}
}

// Before the upgrade the SDK had the dialer's 45 s handshake limit and
// nothing shorter. A listener that accepts and never answers the HTTP
// request stands in for a route that stopped carrying packets mid-connect.
func TestAGeminiOpenEndsWithItsContextDuringTheHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	t.Cleanup(func() {
		for {
			select {
			case c := <-accepted:
				_ = c.Close()
			default:
				return
			}
		}
	})
	client := testGenaiClient(t, "ws://"+ln.Addr().String())

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := connectWithin(t, ctx, client, 3*time.Second); err == nil {
		t.Fatal("an open against a server that never answered succeeded")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the open took %v to notice its context had ended", d)
	}
}

// An open whose context has already ended does not dial at all.
func TestAGeminiOpenWithAnEndedContextDoesNotDial(t *testing.T) {
	dialled := false
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = true
		return nil, errors.New("no network in this test")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := connectGenai(ctx, testGenaiClient(t, "ws://127.0.0.1:1"), SessionConfig{}.build("")); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if dialled {
		t.Error("an open with an ended context dialled")
	}
}

// The context only bounds the open. A session that opened must survive the
// context ending afterwards — sessionMain cancels its open context the moment
// Connect returns.
func TestAnOpenedGeminiSessionOutlivesItsOpenContext(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"setupComplete":{}}`))
		if _, _, err := c.ReadMessage(); err != nil { // the audio
			return
		}
		_ = c.WriteMessage(websocket.TextMessage,
			[]byte(`{"serverContent":{"outputTranscription":{"text":" after"}}}`))
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := testGenaiClient(t, "ws"+strings.TrimPrefix(srv.URL, "http"))

	ctx, cancel := context.WithCancel(context.Background())
	s, err := connectWithin(t, ctx, client, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	cancel()
	time.Sleep(50 * time.Millisecond) // give a wrongly armed watcher its chance
	g := &genaiSession{session: s}
	if err := g.SendAudio(make([]byte, 3200)); err != nil {
		t.Fatalf("send after the open context ended: %v", err)
	}
	for {
		m, err := g.Receive()
		if err != nil {
			t.Fatalf("receive after the open context ended: %v", err)
		}
		if m.TargetText != "" {
			break
		}
	}
}

// The DefaultDialer is a global: whatever it held before an open, it holds
// after, whether the open succeeded, failed or was abandoned.
func TestAGeminiOpenPutsTheDialerBack(t *testing.T) {
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	var d net.Dialer
	mine := d.DialContext
	for _, start := range []func(net.Dialer) func(context.Context, string, string) (net.Conn, error){
		func(net.Dialer) func(context.Context, string, string) (net.Conn, error) { return nil },
		func(net.Dialer) func(context.Context, string, string) (net.Conn, error) { return mine },
	} {
		want := start(d)
		websocket.DefaultDialer.NetDialContext = want
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, _ = connectGenai(ctx, testGenaiClient(t, "ws://127.0.0.1:1"), SessionConfig{}.build(""))
		cancel()
		if fmt.Sprintf("%p", websocket.DefaultDialer.NetDialContext) != fmt.Sprintf("%p", want) {
			t.Errorf("the dialer was left as %p, want %p", websocket.DefaultDialer.NetDialContext, want)
		}
	}
}

// The name lookup and the TCP connect hear the context too. The SDK dials
// with a background context, so a connect that hangs before any socket
// exists — a route that drops SYNs — had only the dialer's 45 s limit.
func TestAGeminiOpenEndsWithItsContextDuringTheDial(t *testing.T) {
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done() // a connect that never completes
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := connectWithin(t, ctx, testGenaiClient(t, "ws://127.0.0.1:1"), 3*time.Second); err == nil {
		t.Fatal("an open whose dial never completed succeeded")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the dial took %v to notice its context had ended", d)
	}
}

// failingConn passes the HTTP upgrade and refuses every write after it, and
// records being closed.
type failingConn struct {
	net.Conn
	writes int
	closed chan struct{}
}

func (c *failingConn) Write(b []byte) (int, error) {
	c.writes++
	if c.writes > 1 { // the first write is the upgrade request
		return 0, errors.New("the network went away")
	}
	return c.Conn.Write(b)
}

func (c *failingConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return c.Conn.Close()
}

// When the setup write fails the SDK returns its error and leaves the socket
// open; the open closes it.
func TestAFailedGeminiSetupWriteClosesItsSocket(t *testing.T) {
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	fc := &failingConn{closed: make(chan struct{})}
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		fc.Conn = c
		return fc, nil
	}
	_, err := connectWithin(t, context.Background(), testGenaiClient(t, "ws"+strings.TrimPrefix(srv.URL, "http")), 5*time.Second)
	if err == nil {
		t.Fatal("an open whose setup write failed succeeded")
	}
	select {
	case <-fc.closed:
	default:
		t.Errorf("the socket was left open after %v", err)
	}
}

// silentServer takes the setup and never answers it.
func silentServer(t *testing.T) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// The opener the application runs goes through connectGenai: put back as
// client.Live.Connect, every test above still passed.
func TestTheGeminiOpenerHonoursItsContext(t *testing.T) {
	open := genaiOpenerFor(testGenaiClient(t, silentServer(t)), SessionConfig{})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	got := make(chan error, 1)
	go func() {
		s, err := open(ctx, "")
		if s != nil {
			_ = s.Close()
		}
		got <- err
	}()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("an open against a server that never answered succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the opener ignored its context")
	}
}

// One connect at a time: the dialer is a global, and two connects swapping
// it raced (seven DATA RACE reports in the red team's run). A dial that
// holds on until released stands in for a slow connect; a second open must
// not reach the dialer while the first is in it.
func TestGeminiConnectsTakeTurns(t *testing.T) {
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	entered := make(chan struct{}, 2)
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	client := testGenaiClient(t, "ws://127.0.0.1:1")
	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	go func() { _, _ = connectGenai(ctxA, client, SessionConfig{}.build("")); close(doneA) }()
	<-entered

	ctxB, cancelB := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelB()
	doneB := make(chan struct{})
	go func() { _, _ = connectGenai(ctxB, client, SessionConfig{}.build("")); close(doneB) }()
	select {
	case <-entered:
		t.Fatal("a second connect dialled while the first was still connecting")
	case <-time.After(200 * time.Millisecond):
	}
	cancelA()
	<-doneA
	select {
	case <-entered: // B's turn
	case <-time.After(time.Second):
		t.Fatal("the second connect never got its turn")
	}
	cancelB()
	<-doneB
}

// Waiting for its turn hears the context: an open behind a slow one gives up
// when its own context ends, not when the slow one finishes.
func TestWaitingForAGeminiConnectHearsTheContext(t *testing.T) {
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	entered := make(chan struct{}, 1)
	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	client := testGenaiClient(t, "ws://127.0.0.1:1")
	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	go func() { _, _ = connectGenai(ctxA, client, SessionConfig{}.build("")); close(doneA) }()
	t.Cleanup(func() { cancelA(); <-doneA })
	<-entered

	ctxB, cancelB := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelB()
	start := time.Now()
	if _, err := connectWithin(t, ctxB, client, 2*time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the waiting open's own deadline", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the waiting open took %v to give up", d)
	}
}

// A dial that ignores its context and hands back a socket after the open
// was abandoned: the socket is closed on arrival. Without that the SDK went
// on to wait for setupComplete on it, for ever, holding everyone's turn.
func TestASocketThatArrivesAfterTheOpenEndedIsClosed(t *testing.T) {
	url := silentServer(t)
	old := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() { websocket.DefaultDialer.NetDialContext = old })
	websocket.DefaultDialer.NetDialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
		time.Sleep(300 * time.Millisecond) // deaf to the context
		var d net.Dialer
		return d.DialContext(context.Background(), network, addr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := connectWithin(t, ctx, testGenaiClient(t, url), 2*time.Second); err == nil {
		t.Fatal("an abandoned open succeeded")
	}
}
