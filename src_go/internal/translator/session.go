package translator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/genai"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
)

// --- Preview model contract. Change these here and nowhere else. -----------

const (
	// Model is the only Gemini model this application talks to. Since
	// 1.19.0 it is Gemini 4, whose sessions Google states last 60 minutes;
	// gemini-3.5-live-translate-preview ended them about every nine.
	Model = "gemini-4-live-translate"
	// AudioMIME describes the chunks sent upstream.
	AudioMIME = "audio/pcm;rate=16000"
)

// ResponseModalities is audio-only. This model has no text output; the captions
// come from OutputAudioTranscription. Setting TEXT fails the session.
var ResponseModalities = []genai.Modality{genai.ModalityAudio}

// Message is one server message, reduced to the parts this application acts on.
// Normalising here is what lets the tests drive a fake session without building
// SDK types.
type Message struct {
	// GoAway is the shutdown warning that triggers a pre-emptive reconnect.
	GoAway     bool
	GoAwayLeft time.Duration

	// ResumeHandle is a new resumption handle, when the server offered one.
	ResumeHandle string

	// SourceText is the transcription of what was heard.
	SourceText string
	// TargetText is the translation. This is what goes on screen.
	TargetText string
	// TurnComplete is the end-of-turn boundary — the only one the API reports
	// reliably. Transcription.Finished exists in the SDK but does not arrive in
	// practice, so never wait on it.
	TurnComplete bool
	// Audio is the translated speech, 24 kHz mono PCM16 (audio.TranslatedRate).
	//
	// It must be read whether or not anyone is listening — failing to consume
	// it stalls the stream — so this is nil only when the message carried none.
	// Until 1.2.0 it was an int counting bytes that went straight in the bin.
	Audio []byte
}

// liveSession is one open connection. The genai implementation is below; the
// tests supply a fake.
type liveSession interface {
	// SendAudio pushes one PCM chunk upstream.
	SendAudio(chunk []byte) error
	// Receive blocks until the next message, or fails when the session ends.
	Receive() (Message, error)
	// Close ends the session. Safe to call more than once.
	Close() error
}

// sessionOpener opens a session. handle is the resumption handle to offer, or
// "" for a fresh session.
type sessionOpener func(ctx context.Context, handle string) (liveSession, error)

// genaiSession adapts the SDK's session to liveSession.
type genaiSession struct {
	session genaiConn
}

// genaiConn is the part of *genai.Session used here — an interface only so
// a test can hold a write open, which a real socket does only when its
// buffers happen to fill.
type genaiConn interface {
	SendRealtimeInput(genai.LiveRealtimeInput) error
	Receive() (*genai.LiveServerMessage, error)
	Close() error
}

var _ genaiConn = (*genai.Session)(nil)

// geminiWriteTimeout bounds one send, as openAIWriteTimeout does OpenAI's. The
// SDK keeps its socket to itself, so there is no write deadline to set: a
// timer closes the session instead, which is what unblocks a write and ends
// the receive loop. Without it a network that stopped carrying packets in
// mid-session left sendLoop blocked, the dot green and the captions stopped,
// until the system gave up on the connection or the 59-minute self-warning
// swapped the session.
//
// Ten seconds from when the write blocks, which is only once the socket's
// send buffer is full: on loopback TLS 125 chunks (about 550 KB) went in
// first. On a real route the buffer's fill time comes first, and it was not
// measured. A healthy link would need to be under about 3.5 kbit/s to hold
// one frame that long. If the network is still gone, the reconnects that
// follow fail and the run ends in StateError ("Repeated connection
// failures") — a red dot, where it used to sit green and silent.
var geminiWriteTimeout = 10 * time.Second

func (g *genaiSession) SendAudio(chunk []byte) error {
	stalled := make(chan struct{})
	timer := time.AfterFunc(geminiWriteTimeout, func() {
		close(stalled)
		slog.Warn("a send to the service has not finished — closing the session",
			"after", geminiWriteTimeout)
		_ = g.session.Close()
	})
	err := g.session.SendRealtimeInput(genai.LiveRealtimeInput{
		Audio: &genai.Blob{Data: chunk, MIMEType: AudioMIME},
	})
	if !timer.Stop() {
		// The session is closed whether or not this write got through.
		<-stalled
		return fmt.Errorf("%w for %v (%v)", errSendStalled, geminiWriteTimeout, err)
	}
	return err
}

var errSendStalled = errors.New("send stalled")

func (g *genaiSession) Receive() (Message, error) {
	raw, err := g.session.Receive()
	if err != nil {
		return Message{}, err
	}
	return newMessage(raw), nil
}

// newMessage reduces one server message to the parts this application acts on.
//
// Pure, and separate from Receive, so the normalisation can be tested against
// hand-built SDK values — there is no way to fake a *genai.Session, and the
// copying below is worth a test of its own.
func newMessage(raw *genai.LiveServerMessage) Message {
	var msg Message
	if raw == nil {
		return msg
	}
	if raw.GoAway != nil {
		msg.GoAway = true
		msg.GoAwayLeft = raw.GoAway.TimeLeft
	}
	if upd := raw.SessionResumptionUpdate; upd != nil && upd.Resumable && upd.NewHandle != "" {
		msg.ResumeHandle = upd.NewHandle
	}
	if sc := raw.ServerContent; sc != nil {
		if sc.InputTranscription != nil {
			msg.SourceText = sc.InputTranscription.Text
		}
		if sc.OutputTranscription != nil {
			msg.TargetText = sc.OutputTranscription.Text
		}
		msg.TurnComplete = sc.TurnComplete
		if sc.ModelTurn != nil {
			for _, part := range sc.ModelTurn.Parts {
				if part.InlineData == nil {
					continue
				}
				checkAudioRate(part.InlineData.MIMEType)
				// Copied, not referenced. The buffer belongs to the SDK, and
				// whether it is reused between messages is not documented —
				// the failure that would cause is audio that is subtly wrong
				// only under load, which is the worst kind to go looking for.
				msg.Audio = append(msg.Audio, part.InlineData.Data...)
			}
		}
	}
	return msg
}

func (g *genaiSession) Close() error { return g.session.Close() }

// audioRateRE reads the rate out of "audio/pcm;rate=24000".
var audioRateRE = regexp.MustCompile(`rate=(\d+)`)

// warnedRates keeps the complaint below to one line per distinct rate. Blobs
// arrive ten times a second; a plain warning would be ten thousand lines an
// hour.
var warnedRates sync.Map

// checkAudioRate says something when the server stops sending what the player
// was built for.
//
// The rate is a measured constant, not a negotiated one: every blob of every
// run carried rate=24000. If a model revision changes it, the audio does not
// fail — it plays at the wrong pitch, which sounds like the model has developed
// a speech impediment. This turns that into a log line naming the real cause.
func checkAudioRate(mime string) {
	m := audioRateRE.FindStringSubmatch(mime)
	if m == nil {
		return
	}
	rate, err := strconv.Atoi(m[1])
	if err != nil || rate == audio.TranslatedRate {
		return
	}
	if _, seen := warnedRates.LoadOrStore(rate, true); seen {
		return
	}
	slog.Warn("the server is sending audio at an unexpected rate — it will play at the wrong pitch",
		"got", rate, "expected", audio.TranslatedRate, "mime", mime)
}

// newGenaiOpener builds the opener the application runs with.
func newGenaiOpener(apiKey string, cfg SessionConfig) (sessionOpener, error) {
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:  apiKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return nil, err
	}
	return genaiOpenerFor(client, cfg), nil
}

// genaiOpenerFor opens sessions on client; split from newGenaiOpener so a
// test can point the client at a local server and still run this path.
func genaiOpenerFor(client *genai.Client, cfg SessionConfig) sessionOpener {
	return func(ctx context.Context, handle string) (liveSession, error) {
		session, err := connectGenai(ctx, client, cfg.build(handle))
		if err != nil {
			return nil, err
		}
		return &genaiSession{session: session}, nil
	}
}

// geminiConnectSem serialises Gemini connects: connectGenai reaches the SDK's
// socket through gorilla's DefaultDialer, which is a global. A channel, not a
// mutex, so waiting for it hears the context too.
var geminiConnectSem = make(chan struct{}, 1)

// connectGenai is client.Live.Connect, made to honour ctx. The SDK takes a
// context and ignores it: it dials with websocket.DefaultDialer.Dial (only
// the dialer's own 45 s handshake limit) and then waits for setupComplete
// with no limit at all, so a server that accepted the socket and never
// answered held the open for as long as the connection lasted — after Stop,
// after OpenTimeout, for ever. The supervisor already stopped waiting for it;
// the goroutine and the socket stayed.
//
// The socket is reachable only at the dial, so for the length of one connect
// the DefaultDialer's NetDialContext is replaced with one that records the
// connection it makes, and ctx ending closes it. That ends whatever phase the
// SDK is in — TCP, TLS, the upgrade, the setup write or the wait — with an
// error. The SDK is the only user of the DefaultDialer here (the OpenAI
// session builds its own, see netroute.Install), and every read of it it
// makes happens inside Connect, under geminiConnectSem. Only NetDialContext
// is hooked: nothing here sets the dialer's NetDial or NetDialTLSContext,
// and either would take the dial past the hook.
func connectGenai(ctx context.Context, client *genai.Client, cfg *genai.LiveConnectConfig) (*genai.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case geminiConnectSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-geminiConnectSem }()

	d := websocket.DefaultDialer
	orig := d.NetDialContext
	defer func() { d.NetDialContext = orig }()
	base := orig
	if base == nil {
		var nd net.Dialer
		base = nd.DialContext
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
		ended bool
	)
	d.NetDialContext = func(dctx context.Context, network, addr string) (net.Conn, error) {
		// The SDK dials with a background context; make ctx reach the
		// name lookup and the TCP connect as well.
		dctx, cancel := context.WithCancel(dctx)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		c, err := base(dctx, network, addr)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if ended {
			_ = c.Close()
			return nil, ctx.Err()
		}
		conns = append(conns, c)
		return c, nil
	}

	stopWatch := context.AfterFunc(ctx, func() {
		mu.Lock()
		ended = true
		cs := conns
		mu.Unlock()
		for _, c := range cs {
			_ = c.Close()
		}
	})
	session, err := client.Live.Connect(ctx, Model, cfg)
	if !stopWatch() {
		// ctx ended while the SDK was connecting, and its socket was
		// closed under it. A session the SDK returned anyway is dead.
		if session != nil {
			_ = session.Close()
		}
		return nil, fmt.Errorf("gemini: open abandoned: %w", ctx.Err())
	}
	if err != nil {
		// The SDK does not close its socket when the setup write fails.
		for _, c := range conns {
			_ = c.Close()
		}
		return nil, err
	}
	return session, nil
}

// SessionConfig is what every session is opened with. Surviving 30 minutes
// needs all three of the endurance settings below; see the package comment.
type SessionConfig struct {
	// TargetLanguageCode must be a bare code — "en", not "en-US". The API
	// rejects the region-qualified form, and rejects it a second after
	// setupComplete so it looks like an SDK fault (spikes/RESULTS.md).
	TargetLanguageCode string
	EchoTargetLanguage bool

	// SourceTerms bias recognition of the language being spoken;
	// CaptionTerms bias how names come out in the captions. They must stay
	// separate — a Korean name hint must never reach the output side.
	SourceTerms  []string
	CaptionTerms []string
}

func (c SessionConfig) build(handle string) *genai.LiveConnectConfig {
	echo := c.EchoTargetLanguage
	target := c.TargetLanguageCode
	if target == "" {
		target = "en"
	}
	return &genai.LiveConnectConfig{
		ResponseModalities:       ResponseModalities,
		InputAudioTranscription:  transcription(c.SourceTerms),
		OutputAudioTranscription: transcription(c.CaptionTerms),
		TranslationConfig: &genai.TranslationConfig{
			TargetLanguageCode: target,
			EchoTargetLanguage: &echo,
		},
		// 1) extend the session itself
		ContextWindowCompression: &genai.ContextWindowCompressionConfig{
			SlidingWindow: &genai.SlidingWindow{},
		},
		// 2) keep and reuse the newest handle
		SessionResumption: &genai.SessionResumptionConfig{Handle: handle},
	}
}

// transcription builds the transcription config, with vocabulary hints when
// there are any.
func transcription(terms []string) *genai.AudioTranscriptionConfig {
	if len(terms) == 0 {
		return &genai.AudioTranscriptionConfig{}
	}
	// AdaptationPhrases is not used: the SDK marks it deprecated and describes
	// it identically to CustomVocabulary, so there is nothing it would add.
	return &genai.AudioTranscriptionConfig{CustomVocabulary: terms}
}
