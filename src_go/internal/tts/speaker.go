package tts

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Speaker turns committed caption lines into audio, one at a time, and paces
// the result into a player.
//
// Two things make this more than a `for line := range queue` loop.
//
// Pacing. Synthesis runs about seven times faster than realtime (measured:
// 0.56 s of wall clock for 3.9 s of speech, process spawn included), while
// the player's ring holds PlayRingMS of audio and drops the oldest when it
// overflows. Handing it a whole four-second utterance at once would therefore
// throw most of that utterance away. So the PCM goes out in blocks, no
// further ahead of realtime than leadMS.
//
// Lookahead. The next line is synthesized while this one plays. Windows
// starts a PowerShell for every line, and a line was only synthesized once
// the one before had been handed over — when 0.8 s of it was left to play —
// so any synthesis slower than that left a gap at every line boundary: with
// a speaker who never pauses, the voice broke up at every sentence (1.17).
// One line ahead and no more, so the backlog rule below still decides what is
// dropped.
//
// Backlog. If translation outruns speech — a fast speaker, a long queue — the
// right thing to discard is the oldest line, not the newest. That is playRing's
// rule and it is the same rule for the same reason: a listener wants to hear
// what is being said now, not to fall further behind catching up.
type Speaker struct {
	out   func([]byte)
	synth func(ctx context.Context, voice, text string) ([]byte, error)
	// timeout is synthTimeout; a field so a test need not wait twenty seconds.
	timeout time.Duration

	mu     sync.Mutex
	voice  string
	queue  []string
	closed bool
	wake   chan struct{}

	cancel context.CancelFunc
	done   chan struct{}

	spoken  atomic.Int64
	dropped atomic.Int64
	failed  atomic.Int64
	// streak is how many lines in a row have failed to synthesize. See
	// Failing.
	streak atomic.Int64

	// gen counts Clears. A line remembers the generation it was taken in,
	// and stops being sent the moment Clear moves it on.
	gen atomic.Int64

	// What the log needs to tell a slow synthesizer from a slow network:
	// how long lines took to synthesize, and the lines that were not ready
	// when the one before had finished playing — a gap heard mid-speech.
	synthLines, synthNanos, synthMax atomic.Int64
	late, lateNanos                  atomic.Int64
}

// rendered is a synthesized line on its way to the player.
type rendered struct {
	pcm []byte
	gen int64
	// started is when its synthesis began.
	started time.Time
}

const (
	// blockMS is how much audio is handed to the player at a time.
	blockMS = 100
	// leadMS is how far ahead of realtime the speaker may run. It has to stay
	// under audio.PlayRingMS (2000) or the ring drops what it is given; 800
	// leaves room for the player's own 200 ms pre-buffer and for a late block.
	leadMS = 800
	// queueDepth is how many unspoken lines are kept. Three lines is around
	// twelve seconds of speech; past that a listener is not following a
	// conversation any more, they are listening to a recording of one.
	queueDepth = 3
	// synthTimeout is the longest one line may take to synthesize. A line is
	// rendered in well under two seconds, process start included (see
	// Speaker); a synthesizer that has not answered in twenty has hung, and
	// without a limit one hung PowerShell held the worker — and the voice —
	// for the rest of the session, with nothing in the log.
	synthTimeout = 20 * time.Second
	// waitDelay is how long a killed synthesizer's pipes are waited on.
	waitDelay = 2 * time.Second
)

// NewSpeaker starts the worker. out receives mono PCM16 at Rate, in blocks —
// in the application it is the player's Write.
func NewSpeaker(voice string, out func([]byte)) *Speaker {
	return newSpeakerWith(voice, out, Synthesize)
}

func newSpeakerWith(voice string, out func([]byte), synth func(context.Context, string, string) ([]byte, error)) *Speaker {
	return newSpeakerTimed(voice, out, synth, synthTimeout)
}

func newSpeakerTimed(voice string, out func([]byte), synth func(context.Context, string, string) ([]byte, error), timeout time.Duration) *Speaker {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Speaker{
		out:     out,
		synth:   synth,
		timeout: timeout,
		voice:   voice,
		wake:    make(chan struct{}, 1),
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go s.run(ctx)
	return s
}

// Say queues one line. It never blocks: it is called from the UI goroutine on
// every committed caption line.
func (s *Speaker) Say(text string) {
	text = sanitize(text)
	if text == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.queue = append(s.queue, text)
	for len(s.queue) > queueDepth {
		s.queue = s.queue[1:]
		s.dropped.Add(1)
	}
	s.mu.Unlock()

	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// SetVoice changes the voice for the lines not yet synthesized. The one being
// spoken, and the one synthesized behind it, finish in the old voice rather
// than being cut off mid-word.
func (s *Speaker) SetVoice(voice string) {
	s.mu.Lock()
	s.voice = voice
	s.mu.Unlock()
}

// Voice is the voice the next utterance will use.
func (s *Speaker) Voice() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.voice
}

// Clear drops everything queued, and abandons the line being spoken: no
// further block of it is sent, though one already past the check as Clear
// runs may still go out — the player's own flush catches that one. Used when the session stops, so a
// stale sentence does not arrive after the captions have gone, and when the
// translation is muted — where finishing the line in flight would be up to
// several seconds of speech the room was meant not to hear.
func (s *Speaker) Clear() {
	s.mu.Lock()
	s.queue = nil
	s.gen.Add(1)
	s.mu.Unlock()
}

// Stop ends the worker. Safe to call more than once; the Speaker is finished
// afterwards.
func (s *Speaker) Stop() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.queue = nil
	s.mu.Unlock()

	s.cancel()
	<-s.done
}

// Stats reports what the run did: lines spoken, lines dropped for backlog,
// and lines synthesis refused.
func (s *Speaker) Stats() (spoken, dropped, failed int64) {
	return s.spoken.Load(), s.dropped.Load(), s.failed.Load()
}

// Timing reports how long synthesis took, on average and at most, and how
// many lines were late — not ready when the line before had finished — with
// the silence that left.
func (s *Speaker) Timing() (avg, worst time.Duration, late int64, gap time.Duration) {
	if n := s.synthLines.Load(); n > 0 {
		avg = time.Duration(s.synthNanos.Load() / n)
	}
	return avg, time.Duration(s.synthMax.Load()), s.late.Load(), time.Duration(s.lateNanos.Load())
}

// run plays what render synthesizes, one line behind it.
func (s *Speaker) run(ctx context.Context) {
	defer close(s.done)
	// Unbuffered: render hands a line over only once the one before has been
	// sent, so it is never more than one line ahead.
	ready := make(chan rendered)
	renderDone := make(chan struct{})
	go func() {
		defer close(renderDone)
		s.render(ctx, ready)
	}()
	defer func() { <-renderDone }()

	// audioEnd is when what has been sent will have finished playing, in
	// generation audioGen. A Clear flushes what was sent, so a line of a new
	// generation follows nothing.
	var audioEnd time.Time
	var audioGen int64
	for {
		var r rendered
		select {
		case <-ctx.Done():
			return
		case r = <-ready:
		}
		if r.gen != s.gen.Load() {
			continue // cleared while it was being synthesized
		}
		if r.gen != audioGen {
			audioEnd, audioGen = time.Time{}, r.gen
		}
		now := time.Now()
		if !audioEnd.IsZero() && now.After(audioEnd) && r.started.Before(audioEnd) {
			// Asked for before the last line ran out, and not ready when it
			// did: silence in the middle of speech.
			if s.late.Add(1) == 1 {
				slog.Warn("the local voice could not keep up — a line was not ready in time",
					"silence_ms", now.Sub(audioEnd).Milliseconds(),
					"synth_ms", now.Sub(r.started).Milliseconds())
			}
			s.lateNanos.Add(int64(now.Sub(audioEnd)))
		}
		audioEnd = later(now, audioEnd).Add(time.Duration(len(r.pcm)) * time.Second / time.Duration(Rate*2))
		if s.emit(ctx, r.pcm, r.gen) {
			s.spoken.Add(1)
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// render synthesizes queued lines in order and hands each to run.
func (s *Speaker) render(ctx context.Context, ready chan<- rendered) {
	for {
		text, voice, gen, ok := s.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
				continue
			}
		}
		started := time.Now()
		lineCtx, cancel := context.WithTimeout(ctx, s.timeout)
		pcm, err := s.synth(lineCtx, voice, text)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// Never fatal. A voice that has been uninstalled since it was
			// chosen must not take the captions down with it.
			s.failed.Add(1)
			s.streak.Add(1)
			slog.Warn("could not speak the translation", "voice", voice, "err", err)
			continue
		}
		s.streak.Store(0)
		took := time.Since(started)
		s.synthLines.Add(1)
		s.synthNanos.Add(int64(took))
		for {
			worst := s.synthMax.Load()
			if int64(took) <= worst || s.synthMax.CompareAndSwap(worst, int64(took)) {
				break
			}
		}
		select {
		case ready <- rendered{pcm: pcm, gen: gen, started: started}:
		case <-ctx.Done():
			return
		}
	}
}

func (s *Speaker) next() (text, voice string, gen int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return "", "", 0, false
	}
	text, s.queue = s.queue[0], s.queue[1:]
	return text, s.voice, s.gen.Load(), true
}

// emit paces one utterance into the player and reports whether it finished.
//
// gen is the generation the line was taken in; a Clear since then ends it.
func (s *Speaker) emit(ctx context.Context, pcm []byte, gen int64) bool {
	blockBytes := blockMS * Rate / 1000 * 2
	if blockBytes <= 0 || len(pcm) == 0 {
		return false
	}
	start := time.Now()
	sent := 0
	for off := 0; off < len(pcm); off += blockBytes {
		if s.gen.Load() != gen {
			return false
		}
		end := min(off+blockBytes, len(pcm))
		s.out(pcm[off:end])
		sent += end - off

		// Sleep only when we are running further ahead of realtime than the
		// player's ring can hold.
		played := time.Duration(sent) * time.Second / time.Duration(Rate*2)
		if ahead := played - time.Since(start); ahead > leadMS*time.Millisecond {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(ahead - leadMS*time.Millisecond):
			}
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return true
}

// Failing is how many lines in a row could not be synthesized — zero once one
// is. A voice uninstalled since it was chosen, or a synthesizer the system no
// longer lets run, fails every line; the caller uses this to stop waiting on
// it.
func (s *Speaker) Failing() int { return int(s.streak.Load()) }
