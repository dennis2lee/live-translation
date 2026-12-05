package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

// A device that stops by itself — unplugged, invalidated — used to leave the
// room with captions and no voice until someone stopped the session. Now it
// is noticed on the next tick, said on screen, and reopened a second later.
func TestAStoppedDeviceIsReopened(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	first := factory.last()

	now := time.Now()
	w.checkSpeech(now)
	if factory.count() != 1 {
		t.Fatalf("a healthy device was reopened")
	}

	first.setFault("the output device stopped")
	now = now.Add(tickInterval)
	w.checkSpeech(now)
	if _, stops := first.counts(); stops != 1 {
		t.Errorf("the stopped device was closed %d times, want 1", stops)
	}
	if w.player.Load() != nil {
		t.Error("the stopped device is still the player")
	}
	if !strings.Contains(w.notice, "Translated speech stopped: the output device stopped") {
		t.Errorf("notice %q does not say the speech stopped", w.notice)
	}

	// Not at once: a device being re-plugged needs a moment.
	now = now.Add(tickInterval)
	w.checkSpeech(now)
	if factory.count() != 1 {
		t.Errorf("reopened after %v, want a second's wait", tickInterval)
	}
	w.checkSpeech(now.Add(time.Second))
	if factory.count() != 2 {
		t.Fatalf("not reopened after a second: %d players built", factory.count())
	}
	if starts, _ := factory.last().counts(); starts != 1 || w.player.Load() == nil {
		t.Error("the reopened device is not playing")
	}
}

// A device that will not open is tried again, waiting longer each time —
// before, it was tried once at the start and the session ran voiceless.
func TestADeviceThatWillNotOpenIsTriedAgain(t *testing.T) {
	w, factory := speakingWindow(t)
	factory.startErr = errors.New("device in use by another application")
	start := time.Now()
	w.startPlayer()
	if factory.count() != 1 || w.player.Load() != nil {
		t.Fatal("the first open should have failed")
	}

	// Tries at about 1 s, then 2 s after that, then 4 s after that.
	tried := []time.Duration{}
	for at := time.Duration(0); at <= 8*time.Second; at += tickInterval {
		before := factory.count()
		w.checkSpeech(start.Add(at))
		if factory.count() > before {
			tried = append(tried, at)
		}
	}
	if len(tried) != 3 {
		t.Fatalf("tried at %v, want three tries in eight seconds", tried)
	}
	for i, want := range []time.Duration{time.Second, 3 * time.Second, 7 * time.Second} {
		if d := tried[i] - want; d < 0 || d > 2*tickInterval {
			t.Errorf("try %d at %v, want about %v", i+1, tried[i], want)
		}
	}
	if !strings.Contains(w.notice, "Cannot speak the translation") {
		t.Errorf("notice %q does not say why there is no voice", w.notice)
	}

	// Freed by the other application: the next try gets it.
	factory.startErr = nil
	for at := 8 * time.Second; at <= 24*time.Second && w.player.Load() == nil; at += tickInterval {
		w.checkSpeech(start.Add(at))
	}
	if w.player.Load() == nil {
		t.Error("the device was never opened once it was free")
	}
}

func TestTheWaitsDoubleUpToHalfAMinute(t *testing.T) {
	for n, want := range map[int]time.Duration{
		1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second,
		5: 16 * time.Second, 6: 30 * time.Second, 50: 30 * time.Second,
	} {
		if got := retryDelay(n); got != want {
			t.Errorf("retryDelay(%d) = %v, want %v", n, got, want)
		}
	}
}

// A device that plays without fault for half a minute earns the short wait
// back, so a cable knocked out twice in an hour is not waited on for 30 s.
func TestTheWaitsResetOnceTheDevicePlays(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	w.speech.retries = 5
	now := time.Now()
	w.checkSpeech(now)
	if w.speech.retries != 5 {
		t.Fatal("reset before the device had played for long")
	}
	w.checkSpeech(now.Add(tickInterval))
	w.speech.lastTick = now.Add(speechSettled)
	w.checkSpeech(now.Add(speechSettled + tickInterval))
	if w.speech.retries != 0 {
		t.Errorf("retries = %d after %v of clean playing, want 0", w.speech.retries, speechSettled)
	}
	if factory.count() != 1 {
		t.Error("a healthy device was reopened")
	}
}

// Asleep, the device was silent too, and it takes a moment to resume. Not
// judged until it has had as long as any device gets; judged after that.
func TestSilenceThroughASleepIsNoFault(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	now := time.Now()
	w.checkSpeech(now)
	factory.last().setFault("the output device stopped asking for audio")

	woke := now.Add(10 * time.Minute)
	grace := audio.PlayStallSeconds * time.Second
	for at := time.Duration(0); at < grace; at += tickInterval {
		w.checkSpeech(woke.Add(at))
		if w.player.Load() == nil {
			t.Fatalf("taken down %v after waking, within the grace", at)
		}
	}
	w.checkSpeech(woke.Add(grace))
	if w.player.Load() != nil {
		t.Error("a device still silent after the grace was left alone")
	}
}

// Nothing is watched when nothing should be playing.
func TestNoWatchWithoutSpeechOrSession(t *testing.T) {
	t.Run("speech off", func(t *testing.T) {
		w, factory := speakingWindow(t)
		w.settings.SpeakTranslation = false
		w.checkSpeech(time.Now().Add(time.Hour))
		if factory.count() != 0 {
			t.Error("a player was opened with speech off")
		}
	})
	t.Run("idle", func(t *testing.T) {
		w, factory := speakingWindow(t)
		w.state = translator.StateIdle
		w.checkSpeech(time.Now().Add(time.Hour))
		if factory.count() != 0 {
			t.Error("a player was opened with no session")
		}
	})
}

// A chosen voice that fails line after line — uninstalled by an update, or a
// synthesizer the system no longer lets run — used to fail into the log only,
// leaving the room with no voice at all. After three in a row the model's own
// voice takes over, and the screen says so.
func TestAFailingVoiceGivesWayToTheModelsVoice(t *testing.T) {
	w, _ := speakingWindow(t)
	w.startPlayer()
	w.settings = w.settings.WithVoiceFor(w.settings.TargetLanguageCode, "Broken Voice")
	v := &fakeVoice{failing: voiceFailLimit - 1, name: "Broken Voice"}
	w.voice = v
	w.voiceActive.Store(true)

	w.checkSpeech(time.Now())
	if w.voice == nil {
		t.Fatal("gave up on the voice after two failures")
	}
	v.failing = voiceFailLimit
	w.checkSpeech(time.Now())
	if w.voice != nil || w.voiceActive.Load() {
		t.Fatal("the failing voice is still the one speaking")
	}
	if !strings.Contains(w.notice, "not working — using the model's voice") {
		t.Errorf("notice %q does not say the voice was replaced", w.notice)
	}

	if !strings.Contains(w.notice, "Broken Voice") {
		t.Errorf("notice %q does not name the voice", w.notice)
	}

	// A reopened device does not bring the broken voice straight back.
	w.stopPlayer()
	w.startPlayer()
	if w.voice != nil || w.voiceActive.Load() {
		t.Error("reopening the device brought back the voice given up on")
	}

	// The model's audio reaches the player again.
	w.speakAudio([]byte{1, 2, 3, 4})
	if speech, _ := w.player.Load().speaker.(*fakeSpeaker).speechCounts(); speech != 1 {
		t.Errorf("the model's audio was not played after the fallback: %d writes", speech)
	}
}

// A voice given up on stays given up on for the session — a reopened device
// must not bring it straight back — but choosing a voice again tries it.
func TestAGivenUpVoiceStaysDownUntilChosenAgain(t *testing.T) {
	w, _ := speakingWindow(t)
	w.settings = w.settings.WithVoiceFor(w.settings.TargetLanguageCode, "Broken Voice")
	w.speech.brokenVoice = "Broken Voice"
	w.startVoice()
	if w.voice != nil {
		t.Error("the voice given up on was started again")
	}

	old := w.settings
	w.settings = w.settings.WithVoiceFor(w.settings.TargetLanguageCode, "Another Voice")
	w.startPlayer()
	w.stopVoice()
	w.applySpeechChanges(old)
	if w.speech.brokenVoice != "" {
		t.Error("choosing a voice did not clear the one given up on")
	}
	w.stopPlayer()
}

// The cases in applySpeechChanges stop at the first match. A voice and a
// volume changed in one Apply used to leave the old volume — 0 stayed 0 —
// until the next session.
func TestAVolumeChangedWithAVoiceIsApplied(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	old := w.settings
	w.settings = w.settings.WithVoiceFor(w.settings.TargetLanguageCode, "")
	old = old.WithVoiceFor(old.TargetLanguageCode, "Some Voice")
	w.settings.SpeechVolume = 0.3
	w.applySpeechChanges(old)
	got := factory.last().volumeHistory()
	if len(got) == 0 || got[len(got)-1] != 0.3 {
		t.Errorf("volume history %v, want it to end at 0.3", got)
	}
	if factory.count() != 1 {
		t.Error("a volume change reopened the device")
	}
}

// A volume of 0% is legal, and from the room it is indistinguishable from
// speech that is broken. Starting at it says so.
func TestStartingAtZeroVolumeIsSaid(t *testing.T) {
	w, _ := speakingWindow(t)
	w.settings.SpeechVolume = 0
	w.startPlayer()
	if !strings.Contains(w.notice, "Speech volume is at 0%") {
		t.Errorf("notice %q", w.notice)
	}

	w2, _ := speakingWindow(t)
	w2.startPlayer()
	if strings.Contains(w2.notice, "0%") {
		t.Errorf("said at a volume of %v: %q", w2.settings.SpeechVolume, w2.notice)
	}
}

// Captions with no speech from the service for twenty seconds is said once —
// nothing here can fix that, but it should not look like a broken speaker —
// and said again only after speech has come back in between.
func TestCaptionsWithoutSpeechAreSaidOnce(t *testing.T) {
	w, _ := speakingWindow(t)
	w.startPlayer()
	start := time.Now()
	w.speech.since = start
	w.audioAt.Store(0)

	// A caption every second from the start, and no speech at all.
	caption := func(at time.Time) {
		w.speech.noteCaption(at, time.Unix(0, w.audioAt.Load()))
		w.speech.lastTick = at.Add(-tickInterval)
		w.checkSpeech(at)
	}
	for at := time.Second; at < noSpeechSeconds; at += time.Second {
		caption(start.Add(at))
	}
	if w.speech.warnedNoSpeech {
		t.Fatal("warned before twenty seconds")
	}
	caption(start.Add(noSpeechSeconds + time.Second))
	if !w.speech.warnedNoSpeech || !strings.Contains(w.notice, "sending no speech") {
		t.Fatalf("not warned after twenty seconds: notice %q", w.notice)
	}
	w.notice = ""
	caption(start.Add(noSpeechSeconds + 2*time.Second))
	if w.notice != "" {
		t.Errorf("warned twice: %q", w.notice)
	}

	// Speech comes back, then stops again.
	back := start.Add(noSpeechSeconds + 3*time.Second)
	w.audioAt.Store(back.UnixNano())
	caption(back.Add(time.Second))
	if w.speech.warnedNoSpeech {
		t.Fatal("still warned after speech came back")
	}
	for at := 2 * time.Second; at <= noSpeechSeconds+time.Second; at += time.Second {
		caption(back.Add(at))
	}
	if !w.speech.warnedNoSpeech {
		t.Error("not warned again after speech stopped again")
	}
}

// After a pause of twenty seconds or more, the next caption can be handled a
// tick before its own speech. That is not the service dropping speech.
func TestACaptionAheadOfItsSpeechIsNoWarning(t *testing.T) {
	w, _ := speakingWindow(t)
	w.startPlayer()
	start := time.Now()
	w.speech.since = start
	w.audioAt.Store(start.UnixNano())

	// Every check is looked at: a warning that fires and is cleared by the
	// speech a tick later would not show at the end.
	check := func(at time.Time) {
		t.Helper()
		w.speech.lastTick = at.Add(-tickInterval)
		w.checkSpeech(at)
		if w.speech.warnedNoSpeech {
			t.Fatalf("warned %v after the pause, on a caption a tick ahead of its speech",
				at.Sub(start.Add(time.Minute)))
		}
	}
	pause := start.Add(time.Minute)
	w.speech.noteCaption(pause, time.Unix(0, w.audioAt.Load()))
	check(pause.Add(tickInterval))
	w.audioAt.Store(pause.Add(2 * tickInterval).UnixNano())
	for at := 2 * tickInterval; at < 10*time.Second; at += tickInterval {
		if at%time.Second == 0 {
			w.speech.noteCaption(pause.Add(at), time.Unix(0, w.audioAt.Load()))
			w.audioAt.Store(pause.Add(at + tickInterval).UnixNano())
		}
		check(pause.Add(at))
	}
}

// The tries go on all session; the notice does not. Said once, and again only
// when the reason changes (the red team: 14 notices in five minutes, then one
// every 30 s for the rest of the session).
func TestADeviceThatWillNotOpenIsSaidOnce(t *testing.T) {
	w, factory := speakingWindow(t)
	factory.startErr = errors.New("device in use by another application")
	start := time.Now()
	w.startPlayer()
	if !strings.Contains(w.notice, "device in use") {
		t.Fatalf("first failure not said: %q", w.notice)
	}
	w.notice = ""
	for at := time.Duration(0); at < 5*time.Minute; at += tickInterval {
		w.checkSpeech(start.Add(at))
	}
	if factory.count() < 5 {
		t.Fatalf("only %d tries in five minutes", factory.count())
	}
	if w.notice != "" {
		t.Errorf("said again on a retry: %q", w.notice)
	}

	factory.startErr = errors.New("no audio output device found")
	for at := 5 * time.Minute; at < 6*time.Minute && w.notice == ""; at += tickInterval {
		w.checkSpeech(start.Add(at))
	}
	if !strings.Contains(w.notice, "no audio output device found") {
		t.Errorf("a new reason was not said: %q", w.notice)
	}
}

// A device that opens and dies again every time is said once per streak.
func TestADeviceThatKeepsStoppingIsSaidOnce(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	start := time.Now()
	notices := 0
	for at := time.Duration(0); at < 5*time.Minute; at += tickInterval {
		if p := factory.last(); p != nil {
			p.setFault("the output device stopped asking for audio")
		}
		w.notice = ""
		w.checkSpeech(start.Add(at))
		if strings.Contains(w.notice, "Translated speech stopped") {
			notices++
		}
	}
	if factory.count() < 5 {
		t.Fatalf("only %d opens in five minutes", factory.count())
	}
	if notices != 1 {
		t.Errorf("said %d times in five minutes, want once", notices)
	}
}

// The watch is part of the tick: without this the whole feature could be
// unhooked with every other test still passing.
func TestTheTickKeepsTheWatch(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	factory.last().setFault("the output device stopped")
	w.onTick()
	if w.player.Load() != nil {
		t.Error("a tick did not notice the stopped device")
	}
}

// A caption arriving is noted for the no-speech check.
func TestACaptionIsNoted(t *testing.T) {
	w := newTestWindow(t)
	w.onTargetText(" Hello.")
	if w.speech.textAt.IsZero() || w.speech.textRun.IsZero() {
		t.Error("a caption arrived unnoted")
	}
}

// The watch belongs to a session: a voice given up on, or a long backoff,
// does not reach the next one.
func TestStoppingASessionForgetsTheWatch(t *testing.T) {
	w := newTestWindow(t)
	w.speech.retries, w.speech.brokenVoice = 5, "Broken Voice"
	w.speech.warnedNoSpeech = true
	w.StopTranslation()
	if w.speech.retries != 0 || w.speech.brokenVoice != "" || w.speech.warnedNoSpeech {
		t.Errorf("the watch outlived the session: %+v", w.speech)
	}
}

// Silence with no captions is a quiet room, not a fault.
func TestNoCaptionsNoWarning(t *testing.T) {
	w, _ := speakingWindow(t)
	w.startPlayer()
	start := time.Now()
	w.speech.since = start
	w.speech.lastTick = start.Add(time.Minute - tickInterval)
	w.checkSpeech(start.Add(time.Minute))
	if w.speech.warnedNoSpeech {
		t.Error("warned with no captions arriving")
	}
}

// Speech arriving is noted whoever plays it — a chosen local voice included,
// or the warning would fire on every session spoken locally.
func TestSpeechIsNotedEvenWhenALocalVoiceSpeaks(t *testing.T) {
	w, _ := speakingWindow(t)
	w.voiceActive.Store(true)
	w.audioAt.Store(0)
	w.speakAudio([]byte{1, 2})
	if w.audioAt.Load() == 0 {
		t.Error("speech from the service went unnoted with a local voice on")
	}
}
