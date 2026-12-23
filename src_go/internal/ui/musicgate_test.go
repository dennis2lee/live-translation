package ui

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/classify"
	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

// gateModel loads the spike copy of the real model, skipping when absent —
// the same rule as the classify package's own golden tests.
func gateModel(t *testing.T) *classify.Model {
	t.Helper()
	const path = "../../spikes/fixtures/yamnet.tflite"
	if _, err := os.Stat(path); err != nil {
		t.Skipf("model not present — run ./spikes/fixtures/fetch_yamnet.sh")
	}
	m, err := classify.LoadModel(path)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// gatedWindow is a window with the feature on and the loader stubbed.
func gatedWindow(t *testing.T) *Window {
	t.Helper()
	model := gateModel(t)
	w := newTestWindow(t)
	w.loadModel = func() (*classify.Model, error) { return model, nil }
	w.settings.MusicGate = true
	w.settings.MusicGateThreshold = 0.5
	w.settings.MusicGateHold = 2.0
	t.Cleanup(w.stopMusicGate)
	return w
}

func TestMusicGateStaysOffByDefault(t *testing.T) {
	w := newTestWindow(t)
	if w.settings.MusicGate {
		t.Error("MusicGate is on by default — it needs a model download nobody asked for")
	}
	if f := w.musicFilter(); f != nil {
		t.Error("a filter was built with the feature off")
	}
	if w.musicGate != nil {
		t.Error("a gate exists with the feature off")
	}
}

func TestMusicFilterBuildsAGate(t *testing.T) {
	w := gatedWindow(t)
	f := w.musicFilter()
	if f == nil {
		t.Fatal("no filter with the feature on and a model available")
	}
	if w.musicGate == nil {
		t.Fatal("no gate behind the filter")
	}
	got := w.musicGate.Tuning()
	if got.Threshold != 0.5 || got.HoldSeconds != 2.0 {
		t.Errorf("gate tuning = %+v, want the settings values", got)
	}
}

// A missing or corrupt model must not stop the session. Captions are the
// product; the gate is a refinement.
func TestAMissingModelIsNotFatal(t *testing.T) {
	w := newTestWindow(t)
	w.loadModel = func() (*classify.Model, error) { return nil, errors.New("no such file") }
	w.settings.MusicGate = true

	f := w.musicFilter()
	if f != nil {
		t.Error("a filter was built with no model")
	}
	if w.notice == "" {
		t.Error("the model failure was silent — the user sees an ungated session with no explanation")
	}
}

func TestStopMusicGateIsSafeTwice(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	w.stopMusicGate()
	w.stopMusicGate()
	if w.musicGate != nil {
		t.Error("the gate survived stopMusicGate")
	}
}

// Slider changes reach a running gate without a translator restart — the
// whole point of tuning against live music.
func TestTuningMovesTheRunningGateInPlace(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	fakeSession(t, w)

	next := w.settings
	next.MusicGateThreshold = 0.7
	next.MusicGateHold = 4.0
	w.applySettings(next)

	if w.musicGate == nil {
		t.Fatal("the gate was torn down by a tuning change")
	}
	got := w.musicGate.Tuning()
	if got.Threshold != 0.7 || got.HoldSeconds != 4.0 {
		t.Errorf("gate tuning = %+v after Apply, want 0.7/4.0", got)
	}
}

// The model survives gate teardown: loading dequantizes four million weights,
// and a stop/start must not pay that twice.
func TestTheModelIsLoadedOnce(t *testing.T) {
	w := gatedWindow(t)
	loads := 0
	inner := w.loadModel
	w.loadModel = func() (*classify.Model, error) { loads++; return inner() }

	w.musicFilter()
	w.stopMusicGate()
	w.musicFilter()
	w.stopMusicGate()

	if loads != 1 {
		t.Errorf("the model was loaded %d times across two sessions, want 1", loads)
	}
}

// The ♪ follows the gate: shown while it suppresses, gone when it opens and
// when the session ends.
func TestTheNoteIndicatorFollowsTheGate(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()

	w.view.SetMusicGated(true)
	if !w.view.MusicGated() {
		t.Fatal("the view refused the indicator")
	}
	w.stopMusicGate()
	if w.view.MusicGated() {
		t.Error("stopping the gate left the ♪ on screen")
	}
}

// StopTranslation always retires the gate, translator or none.
func TestStopTranslationRetiresTheGate(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	w.state = translator.StateRunning

	w.StopTranslation()

	if w.musicGate != nil {
		t.Error("StopTranslation left the gate running")
	}
}

// A restart that finds no API key leaves the session running, so it must leave
// that session's gate running with it. The gate used to be retired before the
// key was looked for: the translator that carried on still held its Filter,
// and a gate with no worker never changes its mind — one retired during a song
// withheld every chunk from then on, with the ♪ gone and the sliders reaching
// nothing.
func TestARestartWithNoKeyKeepsTheRunningGate(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	gate := w.musicGate
	fakeSession(t, w)
	w.view.SetMusicGated(true)
	built := false
	w.buildTranslator = func(*audio.Ring, string) (*translator.Translator, error) {
		built = true
		return nil, errors.New("no network in tests")
	}

	w.restartTranslator(restartForSettings)

	if built {
		t.Fatal("a translator was built with no key stored — this is not the path under test")
	}
	if !strings.Contains(w.notice, "API key required") {
		t.Fatalf("notice = %q, want the missing-key notice", w.notice)
	}
	if w.musicGate != gate {
		t.Error("the gate of the session that is still running was retired")
	}
	if !w.view.MusicGated() {
		t.Error("the ♪ was cleared while the running session's gate is still closed")
	}
}

// A restart that does go ahead retires the old gate before the next is built.
// musicFilter writes the new gate over the same field, so an old one still
// there at that point is never closed and its worker runs for ever.
func TestARestartRetiresTheOldGateBeforeBuildingTheNext(t *testing.T) {
	w := gatedWindow(t)
	if err := config.SaveKey(config.ProviderGemini, "AIza-gemini", false); err != nil {
		t.Fatal(err)
	}
	w.musicFilter()
	atBuild := w.musicGate
	fakeSession(t, w)
	built := false
	w.buildTranslator = func(*audio.Ring, string) (*translator.Translator, error) {
		built = true
		atBuild = w.musicGate
		return nil, errors.New("no network in tests")
	}

	w.restartTranslator(restartForSettings)

	if !built {
		t.Fatal("no translator was built with a key stored — this is not the path under test")
	}
	if atBuild != nil {
		t.Error("the old session's gate was still in place when the next translator was built")
	}
}

// With nothing running there is no session to keep a gate for.
func TestARestartWithNothingRunningRetiresTheGate(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()

	w.restartTranslator(restartForSettings)

	if w.musicGate != nil {
		t.Error("a gate was left with no capture and no session behind it")
	}
}

// The ♪ is shown while the gate holds audio back from a session that is still
// trying, and not beside an error: a translator that gave up keeps its gate
// until Stop, and a gate closed then never reopens.
func TestTheNoteIsNotShownBesideAnError(t *testing.T) {
	closed := func() bool { return true }
	open := func() bool { return false }
	for _, c := range []struct {
		state translator.State
		gate  func() bool
		want  bool
	}{
		{translator.StateRunning, closed, true},
		{translator.StateConnecting, closed, true},
		{translator.StateRunning, open, false},
		{translator.StateRunning, nil, false},
		{translator.StateError, closed, false},
	} {
		if got := musicNoteShown(c.state, c.gate); got != c.want {
			t.Errorf("state %s, gate set %v: shown %v, want %v", c.state, c.gate != nil, got, c.want)
		}
	}
}

// holdGateShut makes every gate report closed, as one holding back a song.
func holdGateShut(t *testing.T) {
	t.Helper()
	was := gateIsClosed
	t.Cleanup(func() { gateIsClosed = was })
	gateIsClosed = func(*classify.Gate) bool { return true }
}

// The error clears the ♪ at once, with the gate still shut.
func TestAnErrorClearsTheNote(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	holdGateShut(t)
	w.onStateChanged(translator.StateRunning, "")
	if !w.view.MusicGated() {
		t.Fatal("a shut gate on a running session shows no ♪ — this is not the path under test")
	}

	w.onStateChanged(translator.StateError, "Repeated connection failures")

	if w.view.MusicGated() {
		t.Error("the ♪ is still beside the error")
	}
}

// And the tick does not put it back: it reads the gate twice a second, and a
// gate shut when the translator gave up stays shut.
func TestTheTickKeepsTheNoteOffBesideAnError(t *testing.T) {
	w := gatedWindow(t)
	w.musicFilter()
	holdGateShut(t)
	w.state = translator.StateRunning
	w.onTick()
	if !w.view.MusicGated() {
		t.Fatal("a shut gate on a running session shows no ♪ after a tick — this is not the path under test")
	}

	w.state = translator.StateError
	w.onTick()

	if w.view.MusicGated() {
		t.Error("the tick put the ♪ back beside the error")
	}
}

// --- adaptive session prep -------------------------------------------------

// With no music gate there is no window to wait for, so the predicate must be
// nil rather than a function that always says no: a translator handed one
// would sit out the whole reserve at every reconnect for nothing. This is what
// makes the feature safe to ship switched on.
func TestWithNoGateThereIsNoQuietPredicate(t *testing.T) {
	w := newTestWindow(t)
	w.musicGate = nil
	if w.gateClosed() != nil {
		t.Error("gateClosed returned a predicate with no gate running")
	}
}

// A running gate gives a predicate that reads it. Whether it tracks the gate
// as the gate changes is Gate.Closed's own contract, tested in classify; what
// is tested here is that the window hands over the live gate rather than a
// snapshot of its state taken when the translator was built.
func TestARunningGateGivesAPredicate(t *testing.T) {
	w := newTestWindow(t)
	// A real gate, not &classify.Gate{}: a zero-value gate has no done
	// channel, so the window's shutdown closed a nil channel and the guard
	// logged a panic out of a test that otherwise passed. The nil model is
	// never consulted, because the gate classifies only once it holds a full
	// window of audio and this test feeds it none.
	gate := classify.NewGate(nil, classify.DefaultTuning())
	w.musicGate = gate
	quiet := w.gateClosed()
	if quiet == nil {
		t.Fatal("no predicate with a gate running")
	}
	if quiet() != gate.Closed() {
		t.Error("the predicate does not report what the gate reports")
	}
	// A fresh gate is open, so comparing return values cannot tell the live
	// method from a wrapper that always says no — and that wrapper is the
	// mistake worth catching, because it would sit out the whole reserve at
	// every reconnect and look like the feature simply never fires. So hold
	// the gate shut through the seam and check the predicate follows it both
	// ways: a closure over a value read once would not.
	shut := false
	was := gateIsClosed
	t.Cleanup(func() { gateIsClosed = was })
	gateIsClosed = func(g *classify.Gate) bool { return g == gate && shut }
	shut = true
	if !quiet() {
		t.Error("the gate is shut and the predicate says it is open")
	}
	shut = false
	if quiet() {
		t.Error("the gate opened again and the predicate still says shut")
	}

	// The predicate belongs to the session it was built for. The supervisor
	// reads it on its own goroutine, and a restart replaces w.musicGate on
	// the UI goroutine: reading the field there would race, and read a nil
	// gate once the old one is retired.
	shut = true
	w.musicGate = classify.NewGate(nil, classify.DefaultTuning())
	t.Cleanup(gate.Close) // the window's shutdown retires the newer one
	if !quiet() {
		t.Error("the predicate followed the window's newer gate, not the one it was built for")
	}
}

// Every option the session is opened with has to force a rebuild, or the
// setting silently does nothing until the next restart.
func TestTheSettingsThatNeedAFreshSession(t *testing.T) {
	base := config.Default()
	for name, change := range map[string]func(config.Settings) config.Settings{
		"adaptive session prep": func(s config.Settings) config.Settings {
			s.AdaptiveSessionPrep = !s.AdaptiveSessionPrep
			return s
		},
		"music gate":   func(s config.Settings) config.Settings { s.MusicGate = !s.MusicGate; return s },
		"silence gate": func(s config.Settings) config.Settings { s.SilenceGate = !s.SilenceGate; return s },
		"warm handover": func(s config.Settings) config.Settings {
			s.WarmHandover = !s.WarmHandover
			return s
		},
		"provider": func(s config.Settings) config.Settings {
			s.Provider = config.ProviderOpenAI
			return s
		},
		"target language": func(s config.Settings) config.Settings {
			s.TargetLanguageCode = "ko"
			return s
		},
		"source vocabulary": func(s config.Settings) config.Settings {
			s.VocabularySource = "새 단어"
			return s
		},
		"network adapter": func(s config.Settings) config.Settings {
			s.NetworkAdapter = "Ethernet 2"
			return s
		},
	} {
		if !sessionNeedsRestart(base, change(base)) {
			t.Errorf("%s changed without asking for a fresh session", name)
		}
	}
}

// And the ones that must not: a rebuild punches a hole in the audio, so
// anything that reaches a running session has to stay out of that list.
func TestTheSettingsThatMustNotRestartTheSession(t *testing.T) {
	base := config.Default()
	for name, change := range map[string]func(config.Settings) config.Settings{
		"speech volume":  func(s config.Settings) config.Settings { s.SpeechVolume = 0.1; return s },
		"font size":      func(s config.Settings) config.Settings { s.FontSize = 99; return s },
		"gate threshold": func(s config.Settings) config.Settings { s.MusicGateThreshold = 0.9; return s },
		"gate release":   func(s config.Settings) config.Settings { s.MusicGateRelease = 4; return s },
		"debug logging":  func(s config.Settings) config.Settings { s.DebugLogging = !s.DebugLogging; return s },
		"clear on silence": func(s config.Settings) config.Settings {
			s.ClearAfterSeconds = 9
			return s
		},
		// The key pair alone reaches no session: only the target does, and
		// collect moves it when it has to (LANGUAGE_PAIR_PLAN.md).
		"key pair": func(s config.Settings) config.Settings {
			s.KeyFrom, s.KeyTo = "en", "es"
			return s
		},
	} {
		if sessionNeedsRestart(base, change(base)) {
			t.Errorf("%s asked for a fresh session — every Apply would cut the audio", name)
		}
	}
}

// Nothing changed, nothing to do.
func TestUnchangedSettingsNeedNoRestart(t *testing.T) {
	s := config.Default()
	if sessionNeedsRestart(s, s) {
		t.Error("identical settings asked for a restart")
	}
}
