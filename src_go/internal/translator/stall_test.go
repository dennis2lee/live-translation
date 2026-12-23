package translator

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
)

// A Gemini send that never finishes closes its session, and the supervisor
// opens another. The real SDK session, against a local server that completes
// the setup and then never reads: the socket's buffers fill and the write
// blocks, which is what a network that stops carrying packets does. Before
// the watchdog the run stayed on the stalled session — dot green, captions
// stopped — for as long as the system kept the connection.
func TestAStalledGeminiSendIsReconnected(t *testing.T) {
	old := geminiWriteTimeout
	geminiWriteTimeout = 300 * time.Millisecond
	t.Cleanup(func() { geminiWriteTimeout = old })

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
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      "not-a-key",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: "ws" + strings.TrimPrefix(srv.URL, "http")},
	})
	if err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	open := func(ctx context.Context, handle string) (liveSession, error) {
		s, err := connectGenai(ctx, client, SessionConfig{}.build(handle))
		if err != nil {
			return nil, err
		}
		opens.Add(1)
		return &genaiSession{session: s}, nil
	}
	ring := audio.NewRing(audio.ChunkBytes * 64)
	tr, err := New(Options{Ring: ring, open: open})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.Stop)

	// Keep the ring full, so the sender writes as fast as the socket takes it.
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		chunk := tone(16000, 1600*8, 440)
		for {
			select {
			case <-done:
				return
			default:
			}
			ring.Write(chunk)
			time.Sleep(200 * time.Microsecond)
		}
	}()
	t.Cleanup(func() { close(done); wg.Wait() })

	deadline := time.Now().Add(20 * time.Second)
	for opens.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("still on the first session after 20 s (chunks sent %d)", tr.Stats().ChunksSent)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// blockedConn is a Gemini connection whose writes never finish until it is
// closed — a send stuck on a socket with nowhere to put the bytes.
type blockedConn struct {
	closed    chan struct{}
	closeOnce sync.Once
}

func (b *blockedConn) SendRealtimeInput(genai.LiveRealtimeInput) error {
	<-b.closed
	return net.ErrClosed
}

func (b *blockedConn) Receive() (*genai.LiveServerMessage, error) {
	<-b.closed
	return nil, net.ErrClosed
}

func (b *blockedConn) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

// The watchdog closes the session, which is what gets a blocked write back:
// reporting the stall only once the write returns would wait for ever on a
// write that never does.
func TestAStalledGeminiSendClosesItsSession(t *testing.T) {
	old := geminiWriteTimeout
	geminiWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { geminiWriteTimeout = old })
	conn := &blockedConn{closed: make(chan struct{})}
	s := &genaiSession{session: conn}

	result := make(chan error, 1)
	go func() { result <- s.SendAudio(make([]byte, audio.ChunkBytes)) }()

	select {
	case err := <-result:
		if !errors.Is(err, errSendStalled) {
			t.Errorf("err = %v, want a stalled send", err)
		}
	case <-time.After(2 * time.Second):
		conn.Close()
		t.Fatal("the blocked send was still waiting after 2 s")
	}
}

// A send that finishes in time leaves the session alone.
func TestAPromptGeminiSendKeepsItsSession(t *testing.T) {
	old := geminiWriteTimeout
	geminiWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { geminiWriteTimeout = old })
	conn := &promptConn{}
	s := &genaiSession{session: conn}
	for i := 0; i < 5; i++ {
		if err := s.SendAudio(make([]byte, audio.ChunkBytes)); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond) // past every timer
	if conn.closes.Load() != 0 {
		t.Error("a send that finished in time closed the session")
	}
}

type promptConn struct{ closes atomic.Int32 }

func (p *promptConn) SendRealtimeInput(genai.LiveRealtimeInput) error { return nil }
func (p *promptConn) Receive() (*genai.LiveServerMessage, error)      { return nil, net.ErrClosed }
func (p *promptConn) Close() error                                    { p.closes.Add(1); return nil }
