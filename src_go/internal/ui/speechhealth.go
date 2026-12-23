package ui

import (
	"log/slog"
	"time"

	"fyne.io/fyne/v2"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

const (
	// speechRetryMax is the longest wait between tries at an output device
	// that will not open, or keeps stopping. The first wait is a second and
	// each one doubles: a device being re-plugged is back within a try or
	// two, and one held by another application is not knocked on more than
	// twice a minute.
	speechRetryMax = 30 * time.Second
	// speechSettled is how long a reopened device has to play without fault
	// before the waits go back to the shortest.
	speechSettled = 30 * time.Second
	// voiceFailLimit is how many lines in a row a chosen local voice may fail
	// before the model's voice takes over. One failure can be a line the
	// synthesizer chokes on; three in a row is a voice that is not working.
	voiceFailLimit = 3
	// noSpeechRun is how long captions must have kept arriving, with no speech
	// at all since the first of them, before noSpeechSeconds is judged. One
	// caption handled a tick before its own audio, after a long pause, is not
	// the service dropping speech (the red team, 1.16.2).
	noSpeechRun = 5 * time.Second
	// noSpeechSeconds is how long captions may arrive with no speech from the
	// service before the screen says so. Gemini sends speech continuously,
	// silence included, and OpenAI sends it with every translation; twenty
	// seconds of captions and nothing to hear is the service, not the room.
	noSpeechSeconds = 20 * time.Second
	// noSpeechRestartEvery is how often captions without speech may reconnect
	// the session by themselves. Once is what pressing 0 did in the field,
	// and it brought the voice back; more often than this, a service that
	// has stopped speaking for good would have the captions stutter all
	// session for nothing.
	noSpeechRestartEvery = 5 * time.Minute
	// outputCheckEvery is how often a session compares the device it plays
	// on with the one it would open now. Opened by its ID, a device keeps
	// playing after the system's default has moved elsewhere — to a headset
	// plugged in, a display woken, a remote session — and nothing stops, so
	// nothing else here notices: the voice simply goes somewhere nobody is
	// listening until the session is restarted.
	outputCheckEvery = 2 * time.Second
	// followLimit is how many times a minute the session may reopen its
	// device to follow the default. Each reopen is a gap in the voice; a
	// system whose default keeps changing, or that lists one device and
	// opens another, would otherwise chop the voice every outputCheckEvery.
	followLimit = 3
	// tickGap is a pause between ticks that means the process was suspended —
	// the machine asleep, say. The device was silent through it too, and that
	// is not a fault.
	tickGap = time.Second
)

// speechWatch is what checkSpeech keeps between ticks.
type speechWatch struct {
	// retries counts tries at the device since it last played without
	// fault for speechSettled; retryAt is when the next one is due.
	retries  int
	retryAt  time.Time
	openedAt time.Time
	// brokenVoice is a local voice given up on in this session, so a reopened
	// device does not bring it straight back.
	brokenVoice string
	lastTick    time.Time
	// holdUntil is the end of the grace after a suspension: a device takes a
	// moment to resume, and its silence until then is not a fault.
	holdUntil time.Time
	// lastOpenErr is the reason the device last would not open, so the
	// notice is repeated only when the reason changes.
	lastOpenErr string
	// outputCheckAt is when the device is next compared with the one the
	// setting would open now; checkingOutput is set while a comparison is
	// out.
	outputCheckAt  time.Time
	checkingOutput bool
	// follows counts reopens to follow the default since followsFrom, for
	// followLimit. followOff ends the following for the session, and
	// outputCheckFailed is set once a failed comparison has been logged.
	follows           int
	followsFrom       time.Time
	followOff         bool
	outputCheckFailed bool

	// since is when the session started; textAt when a caption last arrived,
	// and textRun when the captions arriving since the last speech began.
	// warnedNoSpeech is set while the screen has said the service sends no
	// speech, and cleared when speech comes back. restartedAt is when the
	// session last reconnected for it.
	since          time.Time
	textAt         time.Time
	textRun        time.Time
	warnedNoSpeech bool
	restartedAt    time.Time
}

// noteCaption records a caption arriving. lastSpeech is when the service last
// sent speech; a run of captions starts again after it.
func (s *speechWatch) noteCaption(now, lastSpeech time.Time) {
	if s.textRun.IsZero() || s.textRun.Before(lastSpeech) {
		s.textRun = now
	}
	s.textAt = now
}

func (s *speechWatch) failedToOpen(now time.Time) {
	s.retries++
	s.retryAt = now.Add(retryDelay(s.retries))
}

func (s *speechWatch) opened(now time.Time) { s.openedAt = now }

// retryDelay is the wait before try n+1: 1 s, 2 s, 4 s … up to speechRetryMax.
func retryDelay(n int) time.Duration {
	d := time.Second
	for i := 1; i < n && d < speechRetryMax; i++ {
		d *= 2
	}
	return min(d, speechRetryMax)
}

// checkSpeech keeps the translated voice coming out, or says why it is not.
//
// Called on every tick. Before 1.16.2 the speech had three ways to fall
// silent for good while the captions carried on, and none of them showed on
// screen:
//
//   - the output device stopped — unplugged, switched off, taken by another
//     application, lost by the system's audio service. Nothing noticed until
//     the session was stopped by hand;
//   - the output device would not open when the session started. A notice
//     said so for six seconds, and it was never tried again;
//   - a chosen local voice failed on every line, or hung. That went to the
//     log only, or nowhere.
//
// Now a stopped device is reopened, a device that would not open is tried
// again, and a voice that keeps failing gives way to the model's own — each
// with a notice in the caption area, so the room is not left wondering. And
// if the captions come with no speech from the service at all, the session
// is reconnected, once in a while, and said: it is the one cause that would
// otherwise look exactly like all the others.
func (w *Window) checkSpeech(now time.Time) {
	suspended := !w.speech.lastTick.IsZero() && now.Sub(w.speech.lastTick) > tickGap
	w.speech.lastTick = now
	if !w.settings.SpeakTranslation || w.capture == nil || w.state == translator.StateIdle {
		return
	}

	w.checkSpeechArrives(now)

	if w.voice != nil && w.voice.Failing() >= voiceFailLimit {
		name := w.voice.Voice()
		slog.Warn("the chosen voice is not working — speaking with the model's voice",
			"voice", name, "failed_in_a_row", w.voice.Failing())
		w.showNotice("The voice " + name + " is not working — using the model's voice")
		w.speech.brokenVoice = name
		w.stopVoice()
	}

	ref := w.player.Load()
	if ref == nil {
		if !now.Before(w.speech.retryAt) {
			slog.Info("trying the output device again", "attempt", w.speech.retries+1)
			w.startPlayer()
			if w.player.Load() == nil {
				// On this tick's clock, not the one startPlayer read.
				w.speech.retryAt = now.Add(retryDelay(w.speech.retries))
			}
		}
		return
	}
	if suspended {
		w.speech.holdUntil = now.Add(audio.PlayStallSeconds * time.Second)
	}
	if now.Before(w.speech.holdUntil) {
		return
	}
	fault := ref.Fault(now)
	if fault == "" {
		if w.speech.retries > 0 && now.Sub(w.speech.openedAt) >= speechSettled {
			w.speech.retries = 0
		}
		w.checkOutputDevice(now)
		return
	}
	slog.Warn("translated speech stopped — reopening the output device",
		"reason", fault, "device", w.settings.OutputDeviceName, "attempt", w.speech.retries+1)
	// Said for the first fault of a streak only: a device that dies again
	// after every reopen would otherwise post this every half-minute all
	// session. Before reopening: if the device has gone and another one is
	// used in its place, startPlayer's own notice names both, and that one
	// should win.
	if w.speech.retries == 0 {
		w.showNotice("Translated speech stopped: " + fault + " — reopening")
	}
	w.stopPlayer()
	w.speech.failedToOpen(now)
	// The first reopen waits a second, which is also about how long a device
	// takes to come back after being re-plugged.
}

// checkSpeechArrives acts when captions keep coming and the service has sent
// no speech for noSpeechSeconds. The first time in noSpeechRestartEvery it
// reconnects the session — what pressing 0 did in the field, the one thing
// that brought the voice back. Otherwise it says so, once,
// in the log and on screen, and again only after speech has come back in
// between.
func (w *Window) checkSpeechArrives(now time.Time) {
	last := time.Unix(0, w.audioAt.Load())
	if w.speech.since.After(last) {
		last = w.speech.since
	}
	if w.speech.warnedNoSpeech {
		if now.Sub(last) < noSpeechSeconds {
			w.speech.warnedNoSpeech = false
			slog.Info("translated speech is arriving again")
		}
		return
	}
	captioning := !w.speech.textAt.IsZero() && now.Sub(w.speech.textAt) < 2*time.Second &&
		!w.speech.textRun.Before(last) && now.Sub(w.speech.textRun) >= noSpeechRun
	if !captioning || now.Sub(last) < noSpeechSeconds {
		return
	}
	silent := now.Sub(last).Round(time.Second).Seconds()
	if w.speech.restartedAt.IsZero() || now.Sub(w.speech.restartedAt) >= noSpeechRestartEvery {
		slog.Warn("captions are arriving but the service is sending no speech — reconnecting",
			"seconds_without_speech", silent, "provider", w.settings.Provider)
		w.showNotice("The service stopped sending speech — reconnecting")
		w.speech.restartedAt = now
		w.restartTranslator(restartToReconnect)
		// The new session gets its own noSpeechSeconds.
		w.speech.since = now
		w.speech.textRun = time.Time{}
		return
	}
	w.speech.warnedNoSpeech = true
	slog.Warn("captions are arriving but the service is sending no speech",
		"seconds_without_speech", silent, "provider", w.settings.Provider,
		"reconnected_seconds_ago", now.Sub(w.speech.restartedAt).Round(time.Second).Seconds())
	w.showNotice("Captions are arriving but the service is sending no speech")
	return
}

// checkOutputDevice asks, off the UI goroutine, which device the setting
// would open now, and reopens the player when it is not the one playing.
// Listing the devices is cheap — under a millisecond on a Mac — but it is a
// call into the system's audio service, which is the one thing that may be
// in trouble when this matters.
func (w *Window) checkOutputDevice(now time.Time) {
	if w.speech.followOff || w.speech.checkingOutput || now.Before(w.speech.outputCheckAt) {
		return
	}
	w.speech.outputCheckAt = now.Add(outputCheckEvery)
	w.speech.checkingOutput = true
	name := w.settings.OutputDeviceName
	w.background(func() {
		cur, err := currentOutput(name)
		fyne.Do(func() { w.outputChecked(now, name, cur, err) })
	})
}

// outputChecked reopens the player on cur when it is not the device playing.
//
// Braked two ways, because a reopen is a gap in the voice and a loop of them
// would chop it worse than anything this is here to fix: a reopen that does
// not land on cur — the list and the open disagreeing about which device is
// which — ends the following for the session, and so does a default that
// moves more than followLimit times in a minute.
func (w *Window) outputChecked(now time.Time, name string, cur audio.OutputDevice, err error) {
	w.speech.checkingOutput = false
	ref := w.player.Load()
	if ref == nil || w.shuttingDown.Load() || name != w.settings.OutputDeviceName {
		return
	}
	if err != nil {
		if !w.speech.outputCheckFailed {
			w.speech.outputCheckFailed = true
			slog.Warn("could not tell which output device is current", "err", err)
		}
		return
	}
	was := ref.Device()
	if cur.Same(was) {
		return
	}
	if now.Sub(w.speech.followsFrom) >= time.Minute {
		w.speech.follows, w.speech.followsFrom = 0, now
	}
	if w.speech.follows >= followLimit {
		w.speech.followOff = true
		slog.Warn("the output device keeps changing — no longer following it this session",
			"playing", was.Name, "now", cur.Name, "reopens_this_minute", w.speech.follows)
		return
	}
	w.speech.follows++
	slog.Warn("the output device changed under the session — reopening",
		"playing", was.Name, "now", cur.Name, "setting", w.settings.OutputDeviceName)
	w.reopenOutput("device changed")
	p := w.player.Load()
	if p == nil {
		return // would not open: the retries take it from here
	}
	if !p.Device().Same(cur) {
		w.speech.followOff = true
		slog.Warn("the device opened is not the one listed as current — no longer following it this session",
			"listed", cur.Name, "opened", p.Device().Name)
		return
	}
	w.showNotice("Speaking through " + p.Device().Name)
}

// currentOutput is audio.CurrentOutput, indirected for the tests.
var currentOutput = audio.CurrentOutput
