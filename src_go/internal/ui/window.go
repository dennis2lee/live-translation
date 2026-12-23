package ui

import (
	"fmt"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/captions"
	"github.com/dennis2lee/live-translation/src_go/internal/classify"
	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/logging"
	"github.com/dennis2lee/live-translation/src_go/internal/netroute"
	"github.com/dennis2lee/live-translation/src_go/internal/platform"
	"github.com/dennis2lee/live-translation/src_go/internal/transcript"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
	"github.com/dennis2lee/live-translation/src_go/internal/tts"
)

const (
	tickInterval  = 100 * time.Millisecond
	noticeSeconds = 6 * time.Second

	// SilentInputSeconds: a device routed to silence opens and streams happily,
	// so it looks exactly like nobody talking. Warn once the input has stayed
	// below the noise floor of a live microphone for this long. Measured: a
	// quiet room reads about −36 dBFS on a built-in mic, while an input with
	// nothing routed to it reads −88.
	SilentInputSeconds = 12 * time.Second
	SilentInputPeak    = 0.002 // about −54 dBFS

	// SpeechPeak: above this the input counts as somebody speaking, which holds
	// the captions on screen even while the model has stopped sending
	// fragments.
	//
	// This was 0.05 (−26 dBFS) in both builds and it was **above the level
	// people actually speak at**, so the guard never fired: measured with the
	// Preferences level meter on 2026-08-06, speech into the built-in
	// microphone peaked −32.7 to −38.4 dBFS, and CLAUDE.md records −36. The
	// buffer therefore believed the room was silent throughout a sermon and
	// wiped the captions on the 2 s timer between sentences — the reported
	// "captions go blank while I am still talking".
	//
	// −45 dBFS sits in the measured gap: about 7 dB below the quietest speech
	// and 8 dB above the loudest reading from a quiet room (−53 to −73).
	SpeechPeak = 0.0056 // about −45 dBFS
)

// FontSizeChoices and LineCountChoices are the menu presets.
var (
	FontSizeChoices  = []int{24, 32, 44, 56, 72, 96}
	LineCountChoices = []int{1, 2, 3, 4}
)

var statusText = map[translator.State]string{
	translator.StateIdle:         "Idle",
	translator.StateConnecting:   "Connecting",
	translator.StateRunning:      "Translating",
	translator.StateReconnecting: "Reconnecting",
	translator.StateError:        "Error",
}

// indicatorForState maps a connection state to the dot. Connecting and
// reconnecting are reported by the dot, not by text in the caption area.
var indicatorForState = map[translator.State]Indicator{
	translator.StateIdle:         IndicatorIdle,
	translator.StateConnecting:   IndicatorBusy,
	translator.StateReconnecting: IndicatorBusy,
	translator.StateRunning:      IndicatorLive,
	translator.StateError:        IndicatorError,
}

// Window is the caption window and everything hanging off it.
//
// State is touched from the UI goroutine. Translator callbacks arrive on their own
// goroutines and are marshalled across with fyne.Do — the equivalent of the
// Python build's pyqtSignal bridge, and the only way in.
type Window struct {
	app fyne.App
	win fyne.Window

	settings config.Settings
	buffer   *captions.Buffer
	view     *CaptionView
	menus    *menuBar
	// prefs is the open Preferences dialog, or nil. One at a time — see
	// OpenPreferences.
	prefs *prefsDialog

	capture    *audio.Capture
	translator *translator.Translator
	writer     *transcript.Writer

	// player speaks the translation, when SpeakTranslation is on. It is atomic
	// where every other field here is plain, because it is the one thing read
	// from a translator goroutine: OnAudio hands blobs straight to it rather
	// than through fyne.Do, which would push ten blobs a second of audio
	// through the UI thread and make the sound hostage to a repaint.
	player atomic.Pointer[playerRef]
	// newSpeaker builds that player. It is a field only so the tests can drive
	// the start/stop/reopen rules without opening a device — malgo opens real
	// hardware, and a test that needs headphones plugged in is not a test.
	newSpeaker func(deviceName string, sourceRate int) speaker
	// buildTranslator makes the translator a session runs on. Tests replace
	// it so a restart can be driven without opening a socket; nil means
	// newTranslator.
	buildTranslator func(ring *audio.Ring, apiKey string) (*translator.Translator, error)
	// muted is the m key (and Space): the whole translation is muted — no captions on
	// screen, no speech, the dot half red — while the session goes on
	// translating and the transcript goes on recording, so unmuting is
	// instant and nothing is lost from the record. Independent of
	// SpeakTranslation since 1.9.1: it mutes what the room sees, not only
	// what it hears. Deliberately *not* persisted: a mute that outlived a
	// restart is indistinguishable from the feature being broken.
	muted bool
	// keysArmed marks m, Space and f pressed and not yet acted on; keysArmable says
	// the canvas reports key-downs at all. See typedKey. UI goroutine only.
	keysArmed   map[fyne.KeyName]bool
	keysArmable bool

	// musicGate filters the send path for the running session; nil when the
	// feature is off or the model could not be had. yamnet is the loaded
	// model, kept across sessions — loading dequantizes 4 M weights, and a
	// stop/start should not pay that twice.
	// voice speaks the translation locally when the user has chosen a voice.
	// voiceActive is read from the translator's receive goroutine, which is
	// why it is atomic and the pointer is not: everything that touches the
	// pointer runs on the UI goroutine.
	voice       localVoice
	voiceActive atomic.Bool
	// audioAt is when the service last sent translated speech, in UnixNano.
	// Atomic because speakAudio runs on the translator's goroutine.
	audioAt atomic.Int64
	// speech is the watch kept on the output: see checkSpeech. UI goroutine
	// only.
	speech speechWatch

	musicGate *classify.Gate
	yamnet    *classify.Model
	// loadModel reads the model from disk. A field for the same reason
	// newSpeaker is: the tests must not read the real app-support directory,
	// and a test that needs a 4 MB download is not a unit test.
	loadModel func() (*classify.Model, error)

	state       translator.State
	errorDetail string
	notice      string
	noticeUntil time.Time
	startedAt   time.Time
	displayLock platform.DisplaySleepBlocker

	loudAt       time.Time
	warnedSilent bool

	shutdownOnce sync.Once
	stopTick     chan struct{}
	// shuttingDown turns onTick into a no-op. Shutdown signals the tick and
	// never waits for it — see Shutdown for why waiting deadlocks.
	shuttingDown atomic.Bool
	// background runs f off the UI goroutine: go f(), and f() in the tests,
	// which then see its result at once. See checkOutputDevice.
	background func(f func())
}

// NewWindow builds the caption window.
func NewWindow(app fyne.App, settings config.Settings) *Window {
	w := &Window{
		app:       app,
		settings:  settings,
		state:     translator.StateIdle,
		stopTick:  make(chan struct{}),
		keysArmed: map[fyne.KeyName]bool{},
		newSpeaker: func(deviceName string, sourceRate int) speaker {
			return audio.NewPlayer(deviceName, sourceRate)
		},
		background: func(f func()) { go f() },
	}
	w.buffer = newBuffer(settings)
	w.view = NewCaptionView(settings)
	// main chose the adapter already, for the selftest; from here the window
	// owns the setting, and applySettings changes it.
	netroute.Default.Use(settings.NetworkAdapter)
	netroute.Default.OnMissing(w.adapterLost)

	// The version is in the title because a screenshot of a bug report is
	// often all there is to say which build produced it, and the About box is
	// two clicks away from a window that may already be misbehaving.
	w.win = app.NewWindow(WindowTitle())
	// Explicitly, on the app rather than the window, so dialogs carry it too.
	// See icon.go for why leaving it unset does not fall back to the icon
	// compiled into the executable.
	app.SetIcon(AppIcon())
	w.win.SetIcon(AppIcon())
	// No inner padding. Fyne insets the content by theme.Padding() on all four
	// sides by default and paints the exposed strip with the canvas background,
	// which follows the OS light/dark setting. On a Mac in dark mode that strip
	// is black and lands invisibly on the caption view's own black background;
	// on Windows in light mode it is white, and it framed the whole screen in
	// full screen. The caption background has to reach the edge of the display.
	w.win.SetPadded(false)
	w.win.SetContent(w.view)
	w.win.Resize(fyne.NewSize(1280, 800))
	w.win.SetCloseIntercept(func() {
		w.Shutdown()
		w.win.Close()
	})

	w.menus = newMenuBar(w)
	w.win.SetMainMenu(w.menus.menu)
	w.bindKeys()
	w.syncActions()
	w.refreshOverlay()

	if settings.Fullscreen {
		w.applyFullScreen(true)
	}

	// The tick starts with the event loop, not before it. A fyne.Do issued
	// before the driver runs executes inline on the calling goroutine, which
	// is exactly the unmarshalled UI access the framework warns about at
	// launch ("not been migrated to the fyne.Do threading model"). The
	// WaitGroup is armed inside the callback: under the test driver OnStarted
	// never fires, and a Wait armed for a loop that never ran would hang
	// Shutdown for ever.
	app.Lifecycle().SetOnStarted(func() { go w.tickLoop() })
	// A single slot, registered once: coming back to the front — from a text
	// editor writing a word preset, say — re-reads the presets folder.
	app.Lifecycle().SetOnEnteredForeground(w.onForeground)
	return w
}

// Show puts the window on screen and runs the event loop.
func (w *Window) Show() { w.win.ShowAndRun() }

// FyneWindow exposes the underlying window, for the signal handlers in main.
func (w *Window) FyneWindow() fyne.Window { return w.win }

func newBuffer(s config.Settings) *captions.Buffer {
	return captions.New(captions.Options{
		MaxLines:            s.MaxLines,
		Policy:              s.Policy(),
		ClearAfterSeconds:   s.ClearAfterSeconds,
		LineHoldSeconds:     s.LineHoldSeconds,
		CompletePhrasesOnly: s.CompletePhrasesOnly,
		HideDraftWhenEmpty:  !s.ShowDraftWhenEmpty,
		DraftInPlace:        !s.DimDraft,
		WordPieces:          s.Provider == config.ProviderOpenAI,
	})
}

// --- keys -----------------------------------------------------------------

// bindKeys wires the plain-digit shortcuts.
//
// Menu items cannot display a bare-digit accelerator, so the rune handler
// reproduces the behaviour and the item text notes the key — the same
// compromise the Python build makes with "(9)".
func (w *Window) bindKeys() { w.bindKeysOn(w.win.Canvas()) }

// bindKeysOn binds the keys on a canvas — the window's, or in a test one
// that, like the desktop driver's, reports key-downs.
func (w *Window) bindKeysOn(c fyne.Canvas) {
	c.SetOnTypedRune(func(r rune) {
		switch r {
		case '0':
			w.ToggleTranslation()
		case '1':
			w.SetDirectionKey(1)
		case '2':
			w.SetDirectionKey(2)
		case '9':
			w.ToggleCompletePhrases()
		}
	})
	// m and f are bound by key, not by the character typed. Under a Korean
	// input source the character is a jamo the input method holds as
	// unfinished composition (ㅡ can still become ㅢ) until the next key
	// completes it, so a rune binding missed the first press. GLFW reports
	// the key before the input method sees it on macOS (cocoa_window.m,
	// keyDown). On Windows an IME in Hangul mode turns the press into
	// VK_PROCESSKEY, which GLFW drops along with its release: there the key
	// cannot get through, and the Translate menu's Mute item is the way.
	// Space mutes too, bound the same way: by key, never by the ' ' it
	// types, or one press would toggle twice.
	c.SetOnTypedKey(w.typedKey)
	if dc, ok := c.(desktop.Canvas); ok {
		// A real press — not a repeat — arms the key; see typedKey.
		dc.SetOnKeyDown(w.keyDown)
		w.keysArmable = true
	}
}

// isKey reports whether ev is the given letter key. Fyne names a letter by
// asking the current keyboard layout, which under a Korean input source need
// not say "M". When the layout gives no name — in Fyne v2.8.0 the case for any
// multi-byte character, and for unmapped ones — the hardware scan code
// decides. A name it does give is trusted as it is: AZERTY calls the key in
// the US M position ",", and that is not M.
func isKey(ev *fyne.KeyEvent, name fyne.KeyName, letter rune) bool {
	if ev.Name == name {
		return true
	}
	ascii := ev.Name != ""
	for _, r := range ev.Name {
		ascii = ascii && r < 0x80
	}
	return !ascii && ev.Physical.ScanCode == platform.ScanCode(letter)
}

// keyDown arms m, Space and f on a real press. Fyne delivers it for presses only,
// never repeats, while typedKey also receives the repeats of a held key.
//
// Not with Ctrl, Alt or Cmd held: those presses are shortcuts and never reach
// typedKey, so an armed key would stay armed, and a repeat after the modifier
// came up would toggle.
func (w *Window) keyDown(ev *fyne.KeyEvent) {
	if heldModifiers()&^fyne.KeyModifierShift != 0 {
		return
	}
	switch {
	case isKey(ev, fyne.KeyM, 'M'):
		w.keysArmed[fyne.KeyM] = true
	case ev.Name == fyne.KeySpace:
		w.keysArmed[fyne.KeySpace] = true
	case isKey(ev, fyne.KeyF, 'F'):
		w.keysArmed[fyne.KeyF] = true
	}
}

// typedKey acts on m, Space and f once per press: holding m used to toggle
// the mute at the key-repeat rate, landing on whichever state the release
// caught and splitting the transcript's sentence at every toggle. Space is a
// second mute key with the same rule. Escape leaves full screen.
func (w *Window) typedKey(ev *fyne.KeyEvent) {
	press := func(k fyne.KeyName) bool {
		if !w.keysArmable {
			return true // no key-down to wait for on this canvas
		}
		armed := w.keysArmed[k]
		w.keysArmed[k] = false
		return armed
	}
	switch {
	case isKey(ev, fyne.KeyM, 'M'):
		if press(fyne.KeyM) {
			w.ToggleMute()
		}
	case ev.Name == fyne.KeySpace:
		if press(fyne.KeySpace) {
			w.ToggleMute()
		}
	case isKey(ev, fyne.KeyF, 'F'):
		if press(fyne.KeyF) {
			w.toggleFullScreen()
		}
	case ev.Name == fyne.KeyEscape:
		// Spike F2 measured Escape not reaching this handler while full
		// screen on macOS. It works in a window, which is where it is most
		// often wanted, so it stays — but f is the binding relied on.
		if w.win.FullScreen() {
			w.setFullScreen(false)
		}
	}
}

// toggleFullScreen is the f key: full screen hides the menu on the platforms
// that draw it in the window, so this is the way back out — and the only
// reliable one, since Escape was measured not to arrive in full screen. Never
// hide the menu without leaving a key that shows it again.
func (w *Window) toggleFullScreen() { w.setFullScreen(!w.win.FullScreen()) }

// --- settings -------------------------------------------------------------

// update applies and persists a settings change without dropping the session.
func (w *Window) update(change func(*config.Settings)) {
	old := w.settings
	next := w.settings
	change(&next)
	w.applySettings(next.Clamped())
	w.syncPrefs(old)
}

// syncPrefs shows a settings change made outside Preferences in the open
// dialog, if there is one — see prefsDialog.adoptExternal. The dialog's own
// Apply and Cancel call applySettings directly and never come through here.
func (w *Window) syncPrefs(old config.Settings) {
	if w.prefs != nil {
		w.prefs.adoptExternal(old, w.settings)
	}
}

// applySettings takes a full settings replacement, restarting whatever part of
// a live session cannot change in place.
func (w *Window) applySettings(next config.Settings) {
	old := w.settings
	w.settings = next
	if err := config.Save(next); err != nil {
		slog.Error("could not save settings", "err", err)
	}
	// The level changes in the running process. It used to take a relaunch,
	// with nothing on screen saying so — and the one thing debug logging is
	// currently for is measuring a live session.
	if next.DebugLogging != old.DebugLogging {
		logging.SetDebug(next.DebugLogging)
		slog.Info("debug logging changed", "on", next.DebugLogging, "log", logging.Path())
	}
	if next.NetworkAdapter != old.NetworkAdapter {
		// For every connection from here on; the session's is reopened
		// below, so the change is not left waiting for the next handover.
		slog.Info("network adapter changed", "from", orSystemRoute(old.NetworkAdapter),
			"to", orSystemRoute(next.NetworkAdapter))
		netroute.Default.Use(next.NetworkAdapter)
		// A key test or a model download must not reuse a connection kept
		// open on the old adapter.
		netroute.CloseIdleConnections()
	}
	w.applyBufferSettings()
	w.view.ApplySettings(next)
	w.pushLines()
	w.syncActions()
	if next.Fullscreen != old.Fullscreen {
		w.applyFullScreen(next.Fullscreen)
	}
	w.noteDirection(old)
	w.applySessionChanges(old)
}

// applyBufferSettings changes the buffer in place. Rebuilding it would strand
// whatever it had settled but not yet handed to the transcript.
func (w *Window) applyBufferSettings() {
	w.buffer.SetMaxLines(w.settings.MaxLines)
	w.buffer.SetCompletePhrasesOnly(w.settings.CompletePhrasesOnly)
	w.buffer.SetHideDraftWhenEmpty(!w.settings.ShowDraftWhenEmpty)
	w.buffer.SetDraftInPlace(!w.settings.DimDraft)
	w.buffer.SetWordPieces(w.settings.Provider == config.ProviderOpenAI)
	w.buffer.SetClearAfterSeconds(w.settings.ClearAfterSeconds)
	w.buffer.SetLineHoldSeconds(w.settings.LineHoldSeconds)
	w.buffer.SetPolicy(w.settings.Policy())
}

// --- translation control --------------------------------------------------

// ToggleTranslation is the 0 key: start when nothing is running, stop otherwise.
func (w *Window) ToggleTranslation() {
	if w.translator == nil && w.capture == nil {
		w.StartTranslation()
	} else {
		w.StopTranslation()
	}
}

// SetDirectionKey selects key 1's or key 2's direction from the pair set in
// Preferences→Translation (by default 1 = KO→EN, 2 = EN→KO).
//
// The target language is fixed when the session connects, so a live session
// reconnects the translator only. Audio capture and the ring buffer keep
// running, so nothing is lost in the gap. The hint and the transcript note
// come from applySettings, which sees every change of label.
func (w *Window) SetDirectionKey(key int) {
	target := w.settings.KeyTarget(key)
	if target == "" {
		return
	}
	if w.settings.KeyForTarget(w.settings.TargetLanguageCode) == key {
		w.announceDirection() // still show it when re-selecting the same direction
		return
	}
	w.update(func(s *config.Settings) { s.TargetLanguageCode = target })
}

func (w *Window) announceDirection() {
	if w.settings.ShowDirectionHint {
		w.view.ShowHint(w.settings.DirectionLabel(), 0)
	}
}

// noteDirection is the one place a change of direction label is said: on
// screen, and in the transcript of a running session. It fires on a key
// press and on a Preferences change of pair that leaves the target where it
// was but renames it ("KO→EN" becoming "ES→EN"), idle or running — and on
// nothing else.
func (w *Window) noteDirection(old config.Settings) {
	label := w.settings.DirectionLabel()
	if label == old.DirectionLabel() {
		return
	}
	if w.writer != nil {
		w.writer.NoteDirection(label, time.Since(w.startedAt).Seconds())
	}
	w.announceDirection()
}

// ToggleCompletePhrases flips the mode and says so under the caption box, in
// the same style as the direction hint. The 9 key gives no other feedback, and
// a mode that silently changes what the captions withhold looks like a caption
// bug when the key is hit by accident.
//
// Unlike the direction hint this is not gated on ShowDirectionHint: that
// setting quiets an announcement that repeats what was just clicked in a menu,
// while this one is the only confirmation a bare keypress gets.
func (w *Window) ToggleCompletePhrases() {
	w.update(func(s *config.Settings) { s.CompletePhrasesOnly = !s.CompletePhrasesOnly })
	if w.settings.CompletePhrasesOnly {
		w.view.ShowHint("Complete phrases only: on", 0)
	} else {
		w.view.ShowHint("Complete phrases only: off", 0)
	}
}

// applySessionChanges restarts the affected part of a running session.
//
// The audio device is fixed when the stream opens, and the target language and
// the vocabulary hints when the session connects, so those changes cannot apply
// silently.
func (w *Window) applySessionChanges(old config.Settings) {
	if w.state == translator.StateIdle {
		return
	}
	next := w.settings
	if old.AudioDeviceName != next.AudioDeviceName {
		slog.Info("audio device changed while running — restarting capture")
		w.StopTranslation()
		w.StartTranslation()
		return
	}
	w.applySpeechChanges(old)
	// Tuning moves without a restart — the gate reads it per frame. Only the
	// on/off switch rebuilds the translator, below.
	if w.musicGate != nil && next.MusicGate &&
		(old.MusicGateThreshold != next.MusicGateThreshold ||
			old.MusicGateHold != next.MusicGateHold ||
			old.MusicGateRelease != next.MusicGateRelease) {
		w.musicGate.SetTuning(classify.GateTuning{
			Threshold:      next.MusicGateThreshold,
			HoldSeconds:    next.MusicGateHold,
			ReleaseSeconds: next.MusicGateRelease,
		})
	}
	if sessionNeedsRestart(old, next) {
		w.restartTranslator(restartForSettings)
	}
}

// sessionNeedsRestart reports whether a settings change reaches something the
// live session was opened with, and so cannot be applied to the session in
// front of us.
//
// Pure, and separate from applySessionChanges, because it is a list that keeps
// growing: every option read once at open has to be added here, and a list
// that can be read at a glance and tested directly is the difference between
// noticing that and shipping a setting that silently does nothing until the
// next restart.
//
// What is *not* here matters as much. Caption appearance, the music gate's
// tuning sliders, speech volume and the log level all reach a running session
// without a rebuild, and adding one of them here would punch a hole in the
// audio on every Apply.
func sessionNeedsRestart(old, next config.Settings) bool {
	return old.Provider != next.Provider ||
		old.TargetLanguageCode != next.TargetLanguageCode ||
		old.SilenceGate != next.SilenceGate ||
		old.MusicGate != next.MusicGate ||
		old.AdaptiveSessionPrep != next.AdaptiveSessionPrep ||
		old.WarmHandover != next.WarmHandover ||
		old.EchoTargetLanguage != next.EchoTargetLanguage ||
		old.NetworkAdapter != next.NetworkAdapter ||
		vocabularyChanged(old, next)
}

func orSystemRoute(adapter string) string {
	if adapter == netroute.SystemDefault {
		return "system route"
	}
	return adapter
}

// noteNetworkAdapter says so on screen when the chosen adapter is not there
// as a session starts. The session goes ahead on the system's route — the
// log already says that — but someone who chose an adapter for a reason
// should not find out from the bill or the lag.
func (w *Window) noteNetworkAdapter() {
	name := w.settings.NetworkAdapter
	if name == netroute.SystemDefault {
		return
	}
	if _, ok := findAdapter(name); !ok {
		// The log line is netroute's, when the session's dial falls back.
		w.showNotice(adapterMissingNotice(name))
		return
	}
	slog.Info("connecting through the chosen network adapter", "adapter", name)
}

func adapterMissingNotice(name string) string {
	return name + " unavailable — using the system's network"
}

// adapterLost is netroute's report that a connection fell back to the
// system's route because the chosen adapter has gone — a reconnect or a
// handover mid-session, which noteNetworkAdapter at the start cannot see.
// Called on the dialling goroutine.
func (w *Window) adapterLost(name string) {
	fyne.Do(func() {
		if w.shuttingDown.Load() {
			return
		}
		w.showNotice(adapterMissingNotice(name))
	})
}

// findAdapter is netroute.Find, indirected for the tests.
var findAdapter = netroute.Find

// vocabularyChanged reports a change to the word lists that a session would
// actually use. OpenAI takes no vocabulary, so changing the lists there —
// applying a word preset, say — must not cost a restart's gap for nothing. A
// switch to Gemini is a provider change and restarts anyway, picking the new
// lists up.
func vocabularyChanged(old, next config.Settings) bool {
	return next.Provider.SupportsVocabulary() &&
		(old.VocabularySource != next.VocabularySource ||
			old.VocabularyCaptions != next.VocabularyCaptions)
}

// applySpeechChanges brings the player into line with the settings, doing the
// least that will get there.
//
// The last case is the one that matters and the one that gets broken by
// accident: with the output settings unchanged this must do *nothing at all*.
// Reopening the device on every Apply would punch a hole in the sound every
// time any setting on any tab was changed.
func (w *Window) applySpeechChanges(old config.Settings) {
	next := w.settings
	player := w.player.Load()

	switch {
	case !next.SpeakTranslation:
		// The mute is not cleared: it mutes the captions too, and turning
		// speech off says nothing about whether the room should see them.
		// Turning speech back on starts the player at speechGain, which
		// honours the mute.
		w.stopPlayer()
	case player == nil:
		// Off→on, or a device that failed to open last time. Retrying on Apply
		// is how a user who plugged the headphones back in gets sound.
		w.startPlayer()
	case old.OutputDeviceName != next.OutputDeviceName:
		slog.Info("output device changed while running — reopening",
			"from", old.OutputDeviceName, "to", next.OutputDeviceName)
		w.stopPlayer()
		w.startPlayer()
	case old.VoiceFor(old.TargetLanguageCode) != next.VoiceFor(next.TargetLanguageCode):
		// Switching between two local voices is not worth a device restart —
		// the next line simply comes out in the new voice. Switching to or
		// from the model's voice changes which source feeds the player, so
		// the speaker has to come or go. A newly chosen voice gets a fresh
		// chance even if the old one was given up on.
		w.speech.brokenVoice = ""
		switch chosen := next.VoiceFor(next.TargetLanguageCode); {
		case chosen == "":
			w.stopVoice()
		case w.voice == nil:
			w.startVoice()
		default:
			w.voice.SetVoice(chosen)
		}
	}
	// Never reopen for this. The gain is read per block, so the slider takes
	// effect on the next one with no gap. Outside the switch, which stops at
	// its first match: a voice and a volume changed in one Apply used to keep
	// the old volume until the next session.
	if old.SpeechVolume != next.SpeechVolume {
		if p := w.player.Load(); p != nil {
			p.SetVolume(w.speechGain())
		}
	}
}

// Why a session is being restarted, as the end of the notice shown when it
// cannot be: the key has gone, and the running session carries on.
const (
	// A setting the running session cannot pick up changed.
	restartForSettings = "the change will apply next time you start"
	// The session is being reopened because something in it went wrong;
	// nothing was changed, so nothing waits for the next start.
	restartToReconnect = "cannot reconnect"
)

// restartTranslator reopens only the translator session, keeping audio and the
// transcript. why ends the notice shown if the key is missing: the speech
// watchdog's reconnect used to say "the change will apply next time you
// start" about a change nobody had made.
func (w *Window) restartTranslator(why string) {
	if w.capture == nil {
		// Nothing is running, so nothing still holds the gate's Filter.
		w.stopMusicGate()
		return
	}
	apiKey := config.LoadKey(w.settings.Provider)
	if apiKey == "" {
		// The running session keeps translating in the old direction, so this
		// is a notice rather than an error state — but it has to be said. It
		// used to return in silence, and pressing 2 with the key forgotten
		// looked exactly like the key binding being broken.
		//
		// The gate stays with the session it belongs to. It used to be
		// retired above this return, and the translator that kept running
		// still held its Filter: a gate with no worker never changes its
		// mind, so one retired during a song withheld every chunk for the
		// rest of the session — with no ♪ on screen to say why, and no
		// slider that reached it.
		slog.Warn("the session needs a restart, but the API key is gone", "why", why)
		w.showNotice(config.ProviderMenuText[w.settings.Provider] +
			" API key required — " + why)
		return
	}
	if w.translator != nil {
		w.translator.Stop()
		w.translator = nil
	}
	// The old gate's Filter is captured in the old translator's options; a
	// fresh translator needs a fresh gate or the toggle-off case would keep
	// filtering for ever. After the Stop, so the old session's sender is
	// never fed through a gate whose worker has gone; before makeTranslator,
	// which builds the next gate over this field.
	w.stopMusicGate()
	// The player outlives the translator here. Without this, audio the
	// freeze gate holds from the old session's opening would play in front of
	// the new session's first words — possibly in the other language.
	w.resetSpeech()
	tr, err := w.makeTranslator(w.capture.Ring, apiKey)
	if err != nil {
		w.stopMusicGate()
		w.failToStart(err.Error())
		return
	}
	w.translator = tr
	if err := tr.Start(); err != nil {
		w.stopMusicGate()
		w.failToStart(err.Error())
		return
	}
	w.state = translator.StateConnecting
	w.syncActions()
	w.refreshOverlay()
}

// loadYamnet loads (once) the classifier model from the app-support copy.
func (w *Window) loadYamnet() (*classify.Model, error) {
	if w.yamnet != nil {
		return w.yamnet, nil
	}
	load := w.loadModel
	if load == nil {
		load = func() (*classify.Model, error) {
			return classify.LoadModel(classify.ModelPath(platform.AppSupportDir()))
		}
	}
	model, err := load()
	if err != nil {
		return nil, err
	}
	w.yamnet = model
	return model, nil
}

// musicFilter builds the session's music gate, or nil when the feature is off.
//
// A model that is missing or corrupt must not stop the session — captions are
// the product, the gate is a refinement. It logs, says so in the caption
// area, and the session runs ungated.
func (w *Window) musicFilter() func([]byte) [][]byte {
	if !w.settings.MusicGate {
		return nil
	}
	model, err := w.loadYamnet()
	if err != nil {
		slog.Error("music gate unavailable", "err", err)
		w.showNotice("Music filter unavailable — translating everything. Re-download the model in Preferences.")
		return nil
	}
	w.musicGate = classify.NewGate(model, classify.GateTuning{
		Threshold:      w.settings.MusicGateThreshold,
		HoldSeconds:    w.settings.MusicGateHold,
		ReleaseSeconds: w.settings.MusicGateRelease,
	})
	return w.musicGate.Filter
}

// stopMusicGate retires the session's gate and writes its verdict to the log.
func (w *Window) stopMusicGate() {
	if w.musicGate == nil {
		return
	}
	gated, flushed := w.musicGate.GatedMS()
	// gated−flushed is what was never sent — audio the session did not pay
	// for. Flushed audio was sent late, by a reopening.
	slog.Info("music gate closed out", "suppressed_ms", gated-flushed, "flushed_ms", flushed)
	w.musicGate.Close()
	w.musicGate = nil
	w.view.SetMusicGated(false)
}

func (w *Window) newTranslator(ring *audio.Ring, apiKey string) (*translator.Translator, error) {
	return translator.New(w.translatorOptions(ring, apiKey))
}

// translatorOptions is everything a production translator is built from,
// apart from the call that builds it, so tests can check what it is given.
func (w *Window) translatorOptions(ring *audio.Ring, apiKey string) translator.Options {
	// Built here, not inline below: musicFilter is what creates the gate that
	// gateClosed then reads, so the order is load-bearing. Inside a struct
	// literal it would be held up only by the lexical evaluation order, and
	// reordering two fields would silently leave adaptive prep with no window
	// to wait for.
	filter := w.musicFilter()
	quiet := w.gateClosed()

	return translator.Options{
		Ring:     ring,
		APIKey:   apiKey,
		Provider: string(w.settings.Provider),
		Session: translator.SessionConfig{
			TargetLanguageCode: w.settings.TargetLanguageCode,
			EchoTargetLanguage: w.settings.EchoTargetLanguage,
			SourceTerms:        w.settings.SourceTerms(),
			CaptionTerms:       w.settings.CaptionTerms(),
		},
		SilenceGate: w.settings.SilenceGate,
		Filter:      filter,
		// With the gate off, quiet is nil: adaptive prep then does nothing
		// rather than waiting for a window that can never come.
		AdaptiveSessionPrep: w.settings.AdaptiveSessionPrep,
		WarmHandover:        w.settings.WarmHandover,
		QuietMoment:         quiet,
		Callbacks:           w.translatorCallbacks(),
	}
}

// speakAudio hands one blob of translated speech to the player.
//
// This is the one callback that does not hop to the UI goroutine, and that is
// the point: it touches no widget, and it must not queue behind a repaint.
// Ten blobs a second through fyne.Do would make the sound hostage to the
// drawing. The player has its own jitter buffer and its own device thread, so
// the fastest thing to do here is hand the bytes over and return.
//
// With no player — speech switched off, or a device that would not open — the
// bytes go where they went before 1.2.0, which is nowhere.
func (w *Window) speakAudio(pcm []byte) {
	// Before anything else: this is that the service sent speech, whoever
	// ends up playing it. See checkSpeech.
	w.audioAt.Store(time.Now().UnixNano())
	// With a chosen voice the model's audio is dropped here rather than never
	// requested: it is generated whether or not anyone listens, and failing to
	// *read* it stalls the stream. Reading and discarding is the contract.
	if w.voiceActive.Load() {
		return
	}
	if p := w.player.Load(); p != nil {
		p.WriteSpeech(pcm)
	}
}

// startVoice attaches the local synthesizer to the open player, when the user
// has chosen a voice instead of the model's.
//
// Failure is never fatal, and it is never silent either: falling back to the
// model's voice without saying so would look like the setting did nothing.
func (w *Window) startVoice() {
	want := w.settings.VoiceFor(w.settings.TargetLanguageCode)
	if w.voice != nil || want == "" || want == w.speech.brokenVoice {
		return
	}
	if !tts.Available() {
		slog.Warn("local speech synthesis unavailable — using the model's voice")
		w.showNotice("This machine has no local speech synthesis — using the model's voice")
		return
	}
	w.voice = tts.NewSpeaker(want, w.playLocalVoice)
	w.voiceActive.Store(true)
	slog.Info("speaking the translation locally", "voice", want,
		"target", w.settings.TargetLanguageCode)
}

// translatorCallbacks is how the translator reaches the window. A method of
// its own so the wiring — which callback hops to the UI goroutine and which
// must not — can be tested without a session.
func (w *Window) translatorCallbacks() translator.Callbacks {
	return translator.Callbacks{
		// Every one of these arrives on a translator goroutine, so each
		// hops to the UI goroutine before touching anything.
		OnSource: func(text string) {
			fyne.Do(func() {
				if !w.muted {
					w.view.SetSourceText(text)
				}
			})
		},
		OnTarget: func(text string) { fyne.Do(func() { w.onTargetText(text) }) },
		OnState: func(s translator.State, detail string) {
			fyne.Do(func() { w.onStateChanged(s, detail) })
		},
		OnReconnect:    func() { fyne.Do(w.onReconnected) },
		OnTurnComplete: func() { fyne.Do(w.onTurnComplete) },
		// The exception to the rule above, deliberately — see speakAudio.
		OnAudio: w.speakAudio,
		// The same exception: it has to reach the player in order with
		// the audio, which a hop through fyne.Do would not guarantee.
		OnSessionStart: w.markSessionStart,
	}
}

func (w *Window) makeTranslator(ring *audio.Ring, apiKey string) (*translator.Translator, error) {
	if w.buildTranslator != nil {
		return w.buildTranslator(ring, apiKey)
	}
	return w.newTranslator(ring, apiKey)
}

// playLocalVoice plays a chosen local voice. Write, not WriteSpeech: the
// freeze gate is for the model's audio, and a synthesized voice's fading
// final syllable is exactly the shape it removes.
func (w *Window) playLocalVoice(pcm []byte) {
	if p := w.player.Load(); p != nil {
		p.Write(pcm)
	}
}

// markSessionStart tells the player a new session's first audio is next.
// Called on the receive goroutine, like speakAudio, and touches no widget.
func (w *Window) markSessionStart() {
	if p := w.player.Load(); p != nil {
		p.MarkSessionStart()
	}
}

// resetSpeech drops model audio the player is holding for the freeze gate.
func (w *Window) resetSpeech() {
	if p := w.player.Load(); p != nil {
		p.ResetSpeech()
	}
}

// stopVoice detaches it, and hands the output path back to the model's audio.
func (w *Window) stopVoice() {
	// Model audio from before the local voice took over is still held by the
	// freeze gate; it must not play first when the model's voice comes back.
	w.resetSpeech()
	w.voiceActive.Store(false)
	if stats, ok := w.voice.(interface{ Stats() (int64, int64, int64) }); ok {
		spoken, dropped, failed := stats.Stats()
		attrs := []any{"voice", w.voice.Voice(), "spoken", spoken, "dropped", dropped, "failed", failed}
		if timing, ok := w.voice.(interface {
			Timing() (time.Duration, time.Duration, int64, time.Duration)
		}); ok {
			avg, worst, late, gap := timing.Timing()
			attrs = append(attrs, "synth_avg_ms", avg.Milliseconds(), "synth_max_ms", worst.Milliseconds(),
				"late_lines", late, "late_silence_ms", gap.Milliseconds())
		}
		slog.Info("local voice stopped", attrs...)
	}
	if w.voice != nil {
		guard("stopping local speech", w.voice.Stop)
		w.voice = nil
	}
}

// speakLines sends newly committed caption lines to the local voice. Called
// with every drain, so the queue's own bound is what keeps it from growing.
func (w *Window) speakLines(lines []string) {
	// Muted means nothing reaches the room. The lines still go to the
	// transcript; they are only not spoken.
	if w.voice == nil || w.muted {
		return
	}
	for _, line := range lines {
		w.voice.Say(line)
	}
}

// speaker is the output player as the window uses it.
// localVoice is what the window needs of tts.Speaker, so a test can watch
// what would be spoken without a synthesizer.
type localVoice interface {
	Say(text string)
	SetVoice(voice string)
	Voice() string
	Clear()
	Stop()
	// Failing is how many lines in a row could not be synthesized.
	Failing() int
}

type speaker interface {
	Start() (audio.OutputDevice, error)
	Stop()
	Write(pcm []byte)
	// WriteSpeech is Write for the model's own audio, which goes through the
	// freeze gate. A local voice uses Write.
	WriteSpeech(pcm []byte)
	// ResetSpeech drops model audio held for the freeze gate, before the
	// model's stream is replaced.
	ResetSpeech()
	// MarkSessionStart says the next WriteSpeech opens a new session.
	MarkSessionStart()
	// Flush drops what is queued and not yet heard.
	Flush()
	SetVolume(v float64)
	// Fault says why the open device has stopped playing, or "".
	Fault(now time.Time) string
	// Device is the device it opened.
	Device() audio.OutputDevice
}

// playerRef boxes the interface so it can live in an atomic.Pointer.
type playerRef struct{ speaker }

// startPlayer opens the output device, when speech is switched on and a session
// is running.
//
// Failure is never fatal. Captions are the product; sound is an extra, and an
// output device that will not open must not take the session down with it.
func (w *Window) startPlayer() {
	if !w.settings.SpeakTranslation || w.capture == nil {
		return
	}
	if w.player.Load() != nil {
		return
	}
	player := w.newSpeaker(w.settings.OutputDeviceName, audio.TranslatedRate)
	// Muted before the session started stays muted, or m would silently undo
	// itself at every reconnect-shaped restart.
	player.SetVolume(w.speechGain())
	dev, err := player.Start()
	if err != nil {
		slog.Error("could not open the output device", "err", err,
			"device", w.settings.OutputDeviceName, "attempt", w.speech.retries+1)
		// Said once, and again only if the reason changes: the retries go on
		// all session, and a notice every 30 s would cover the captions for a
		// fifth of it (the red team, 1.16.2).
		if why := err.Error(); w.speech.retries == 0 || why != w.speech.lastOpenErr {
			w.showNotice("Cannot speak the translation: " + why)
			w.speech.lastOpenErr = why
		}
		w.speech.failedToOpen(time.Now())
		return
	}
	w.speech.opened(time.Now())
	if w.settings.SpeechVolume == 0 {
		// Legal, and otherwise indistinguishable from speech that is broken.
		w.showNotice("Speech volume is at 0% — raise it in Preferences")
	}
	if w.settings.OutputDeviceName != "" && dev.Name != w.settings.OutputDeviceName {
		slog.Warn("requested output device unavailable", "using", dev.Name)
		w.showNotice(w.settings.OutputDeviceName + " unavailable — playing through " + dev.Name)
	}
	w.player.Store(&playerRef{player})
	w.startVoice()
}

// speechGain is the volume the player should actually run at. Every place that
// sets a gain goes through here, so muting cannot be undone by an unrelated
// Apply and unmuting cannot resurrect a stale volume.
func (w *Window) speechGain() float64 {
	if w.muted {
		return 0
	}
	return w.settings.SpeechVolume
}

// ToggleMute mutes the whole translation, or unmutes it: the captions go
// from the screen, the speech goes silent, and the left half of the dot turns
// red. Whether speech is switched on does not matter — the key mutes what the
// room sees as well as what it hears.
//
// The session keeps running and the transcript keeps recording: unmuting is
// instant, and the record has no hole in it. The screen is cleared both ways —
// going in, so nothing lingers; coming out, so what was said while muted does
// not arrive all at once and stale.
//
// Speech is silenced by gain, at once: mute is pressed when someone walks in.
// Only then, with nothing to be heard, is the output device opened afresh —
// a device gone quiet in a way nothing here can see is back by the unmute.
// Unmuting never reopens: that takes long enough to clip the first word.
func (w *Window) ToggleMute() {
	next := !w.muted
	// Cleared while muted, in both directions: clearing settles a
	// half-sentence into a finished line, and a finished line goes to the
	// local voice — so with the mute lifted first, unmuting spoke what was
	// said while muted (the red team's fourth round).
	w.muted = true
	w.ClearCaptions()
	if w.voice != nil {
		// Including the line being spoken: finishing it would be seconds of
		// speech after a mute, or stale speech after an unmute.
		w.voice.Clear()
	}
	w.muted = next
	if player := w.player.Load(); player != nil {
		// The gain is applied as audio is written, so what is already queued
		// would play on at the old volume — up to two seconds of it. Flushed
		// both ways: nothing more is heard after a mute, and nothing queued
		// silently during one delays what comes after. The order follows the
		// direction: muting silences first, so nothing written between the two
		// is heard; unmuting flushes first, so nothing current written
		// between them is thrown away.
		if w.muted {
			player.SetVolume(w.speechGain())
			player.Flush()
		} else {
			player.Flush()
			player.SetVolume(w.speechGain())
		}
	}
	w.view.SetMuted(w.muted)
	w.syncActions()
	slog.Info("translation mute toggled", "muted", w.muted)
	if w.muted {
		w.showNotice("Translation muted — press m to unmute")
		// Last, so a device that will not open says so over the notice
		// above. Pressing m twice was what people tried when the voice went,
		// and before 1.17 it changed nothing.
		w.reopenOutput("muted")
	} else {
		w.showNotice("Translation unmuted")
	}
}

// reopenOutput closes the output device and opens the one the setting
// names now — the system's current default, or the chosen device back
// after a fallback.
func (w *Window) reopenOutput(why string) {
	if w.player.Load() == nil {
		return
	}
	slog.Info("reopening the output device", "why", why)
	w.stopPlayer()
	w.startPlayer()
}

// stopPlayer releases the output device. Safe when nothing is playing.
func (w *Window) stopPlayer() {
	// The voice first: it writes into the player, and stopping the device out
	// from under a goroutine that is mid-utterance is the shape of bug M3.
	w.stopVoice()
	if player := w.player.Swap(nil); player != nil {
		guard("stopping audio playback", player.Stop)
	}
}

// StartTranslation opens the audio device and the session.
func (w *Window) StartTranslation() {
	if w.state != translator.StateIdle {
		return
	}
	apiKey := config.LoadKey(w.settings.Provider)
	if apiKey == "" {
		w.failToStart(config.ProviderMenuText[w.settings.Provider] +
			" API key required — enter it in Preferences")
		return
	}

	capture := audio.NewCapture(w.settings.AudioDeviceName, audio.RingSeconds)
	dev, err := capture.Start()
	if err != nil {
		w.failToStart(err.Error())
		return
	}
	w.capture = capture

	if w.settings.AudioDeviceName != "" && dev.Name != w.settings.AudioDeviceName {
		slog.Warn("requested device unavailable", "using", dev.Name)
		w.showNotice(w.settings.AudioDeviceName + " unavailable — using " + dev.Name)
	}

	tr, err := w.makeTranslator(capture.Ring, apiKey)
	if err != nil {
		// newTranslator may already have built the gate; its worker must not
		// outlive the session that never was.
		w.stopMusicGate()
		capture.Stop()
		w.capture = nil
		w.failToStart(err.Error())
		return
	}
	w.translator = tr
	w.startedAt = time.Now()
	w.writer = nil
	if w.settings.SaveTranscript {
		writer := transcript.New(transcript.Options{
			Dir:            w.settings.TranscriptDir,
			TargetLanguage: w.settings.TargetLanguageCode,
			Model:          translator.Model,
		})
		if writer.Open(time.Now()) != "" {
			w.writer = writer
		} else {
			w.showNotice("Cannot write the transcript — check folder permissions")
		}
	}

	// Before tr.Start, so the first blob of translated speech already has
	// somewhere to go. A new session gets a fresh watch: a voice that failed
	// last time is tried again, and a device that would not open is retried
	// from the shortest wait.
	w.speech = speechWatch{since: time.Now()}
	w.startPlayer()
	w.noteNetworkAdapter()

	if err := tr.Start(); err != nil {
		w.stopMusicGate()
		w.failToStart(err.Error())
		return
	}
	w.state = translator.StateConnecting
	w.errorDetail = ""
	// Captions are for watching, not typing, so the idle timer would blank the
	// screen mid-session — on battery especially.
	w.displayLock.Acquire(platform.DefaultSleepReason)
	w.loudAt = time.Now()
	w.warnedSilent = false
	w.syncActions()
	w.refreshOverlay()
	w.announceDirection() // report the current direction on start
}

// StopTranslation closes the session and finishes the transcript.
//
// Every step is guarded: a failure to stop the translator must still let the
// audio device close and the transcript be finished, or quitting mid-session
// would leave a half-written file and an open input stream.
func (w *Window) StopTranslation() {
	reconnects := 0
	if w.translator != nil {
		reconnects = w.translator.Stats().Reconnects
	}
	tr, capture, writer := w.translator, w.capture, w.writer
	w.translator, w.capture, w.writer = nil, nil, nil

	if tr != nil {
		guard("stopping the translator", tr.Stop)
	}
	// After the translator, so nothing is still calling Filter.
	guard("stopping the music gate", w.stopMusicGate)
	// After the translator, so nothing is still writing into it.
	w.stopPlayer()
	// The watch belongs to the session. StartTranslation starts a new one;
	// this stops a give-up or a backoff from one session reaching the next.
	w.speech = speechWatch{}
	if capture != nil {
		guard("stopping audio capture", capture.Stop)
	}
	// Hand the display back to the system's idle timer.
	guard("releasing the display sleep assertion", w.displayLock.Release)

	// Make sure the final unsettled sentence reaches the transcript.
	w.buffer.Flush()
	lines := w.buffer.DrainNewCommits()
	if writer != nil {
		guard("finishing the transcript", func() {
			elapsed := time.Since(w.startedAt).Seconds()
			for _, line := range lines {
				writer.AppendLine(line, elapsed)
			}
			writer.Close(elapsed, reconnects)
		})
	}
	// With no transcript the lines are still taken off the buffer above — it
	// outlives the session, and it is the one unbounded structure.

	w.state = translator.StateIdle
	w.errorDetail = ""
	w.syncActions()
	w.refreshOverlay()
}

// failToStart reports a start-up failure through the error state and the red
// dot.
func (w *Window) failToStart(detail string) {
	w.state = translator.StateError
	w.errorDetail = detail
	w.syncActions()
	w.refreshOverlay()
}

// ClearCaptions wipes the display without losing what was said.
func (w *Window) ClearCaptions() {
	w.buffer.Clear()
	// Clear settles whatever was half-written; hand it to the transcript now
	// rather than leaving it for the next tick to find.
	w.recordNewLines()
	w.view.Clear()
	w.refreshOverlay()
}

// --- callbacks, on the UI goroutine ---------------------------------------

func (w *Window) onTargetText(text string) {
	w.speech.noteCaption(time.Now(), time.Unix(0, w.audioAt.Load()))
	if w.buffer.Feed(text, nowSeconds()) {
		w.pushLines()
	}
	w.recordNewLines()
}

// recordNewLines feeds settled lines to the transcript, independent of what is
// displayed.
//
// Drained even with no transcript open. The buffer holds settled lines until
// somebody takes them, and it outlives a session, so returning early here would
// let them pile up for as long as the application runs.
func (w *Window) recordNewLines() {
	lines := w.buffer.DrainNewCommits()
	// Spoken before the writer check: draining is unconditional, and so is
	// speaking. Returning early on a missing writer is what once let
	// _new_commits grow for as long as the application ran.
	w.speakLines(lines)
	if w.writer == nil {
		return // taken and discarded, so nothing accumulates
	}
	elapsed := time.Since(w.startedAt).Seconds()
	for _, line := range lines {
		w.writer.AppendLine(line, elapsed)
	}
}

func (w *Window) onReconnected() {
	w.buffer.NoteReconnect()
	if w.writer != nil && w.translator != nil {
		gaps := w.translator.Stats().GapsMS
		last := 0.0
		if len(gaps) > 0 {
			last = gaps[len(gaps)-1]
		}
		w.writer.NoteReconnect(time.Since(w.startedAt).Seconds(), last)
	}
}

// onTurnComplete settles whatever is still buffered — the server says the turn
// ended. This is what stops complete-phrases mode holding the last phrase of an
// utterance back until the idle timer catches it.
func (w *Window) onTurnComplete() {
	if w.buffer.NoteTurnComplete(nowSeconds()) {
		w.pushLines()
	}
	w.recordNewLines()
}

func (w *Window) onStateChanged(state translator.State, detail string) {
	w.state = state
	w.errorDetail = detail
	w.view.SetMusicGated(musicNoteShown(w.state, w.gateClosed()))
	w.syncActions()
	w.refreshOverlay()
}

// --- tick -----------------------------------------------------------------

func (w *Window) tickLoop() {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			fyne.Do(w.onTick)
		case <-w.stopTick:
			return
		}
	}
}

func (w *Window) onTick() {
	if w.shuttingDown.Load() {
		return
	}
	// One reader per tick: TakePeak resets the meter, so the buffer and the
	// dead-input check have to share the same reading.
	peak, known := w.takeInputPeak()
	speech := captions.SpeechUnknown
	if known {
		if peak >= SpeechPeak {
			speech = captions.SpeechActive
		} else {
			speech = captions.SpeechQuiet
		}
	}
	if w.buffer.Tick(nowSeconds(), speech) {
		w.pushLines()
	}
	w.recordNewLines()
	w.checkSpeech(time.Now())
	if known {
		w.checkInputLevel(peak)
	}
	w.view.SetMusicGated(musicNoteShown(w.state, w.gateClosed()))
	// A notice expires on its own, so the overlay has to be refreshed even when
	// nothing else changed.
	if w.notice != "" && time.Now().After(w.noticeUntil) {
		w.refreshOverlay()
	}
}

// takeInputPeak returns the loudest sample since the last tick, and whether
// anything is open to read from.
func (w *Window) takeInputPeak() (float64, bool) {
	if w.capture == nil || w.state == translator.StateIdle {
		return 0, false
	}
	return w.capture.TakePeak(), true
}

// checkInputLevel notes in the log when the chosen device is delivering nothing
// at all.
//
// A misrouted input streams silence rather than failing, so a dead device is
// otherwise indistinguishable from a quiet room. Deliberately *not* shown in
// the caption area: a silent input is often intentional, and a message that
// covers the captions is worse than the ambiguity.
func (w *Window) checkInputLevel(peak float64) {
	if w.capture == nil || w.state == translator.StateIdle {
		return
	}
	now := time.Now()
	if peak >= SilentInputPeak {
		w.loudAt = now
		w.warnedSilent = false
		return
	}
	if w.warnedSilent || now.Sub(w.loudAt) < SilentInputSeconds {
		return
	}
	w.warnedSilent = true
	name := w.capture.Device().Name
	if name == "" {
		name = "the input device"
	}
	slog.Warn("no signal from the input — check the device and its level",
		"device", name, "seconds", SilentInputSeconds.Seconds())
}

// --- display --------------------------------------------------------------

// pushLines puts the buffer's lines on screen — none while muted. The
// buffer itself carries on, because it is also what feeds the transcript.
func (w *Window) pushLines() {
	if w.muted {
		w.view.SetLines(nil)
	} else {
		w.view.SetLines(w.buffer.DisplayLines())
	}
	w.refreshOverlay()
}

// showNotice shows a warning that is not an error state, for a few seconds.
//
// Without this any message set at start-up is wiped by the next overlay
// refresh, so the user never sees it.
func (w *Window) showNotice(text string) {
	w.notice = text
	w.noticeUntil = time.Now().Add(noticeSeconds)
	w.refreshOverlay()
}

// refreshOverlay updates the indicator. It never opens a modal dialog.
//
// Connecting and reconnecting are conveyed by the dot alone. Errors also print
// their cause, because a red dot is not actionable on its own.
func (w *Window) refreshOverlay() {
	indicator, ok := indicatorForState[w.state]
	if !ok {
		indicator = IndicatorIdle
	}
	w.view.SetIndicator(indicator)
	if w.notice != "" && time.Now().After(w.noticeUntil) {
		w.notice = ""
	}
	if w.state == translator.StateError {
		detail := w.errorDetail
		if detail == "" {
			detail = "Connection failed"
		}
		w.view.SetStatus(detail)
	} else {
		w.view.SetStatus(w.notice)
	}
}

func (w *Window) setFullScreen(on bool) {
	w.update(func(s *config.Settings) { s.Fullscreen = on })
	// applySettings switches the window when the setting changed. When it did
	// not — the setting and the window state have somehow diverged — force the
	// window to match anyway, or the key would do nothing.
	if w.win.FullScreen() != on {
		w.applyFullScreen(on)
	}
}

// applyFullScreen switches the window and keeps the in-window menu in step.
// Every full-screen entry point funnels through here: the `f` and Escape keys,
// the menu item, Preferences Apply, and start-up all reached SetFullScreen
// separately once, and the path that skipped the menu sync shipped the strip.
//
// The order is the second Windows finding (see spikes/RESULTS.md). On the way
// in the menu comes off *before* the mode switch, so the full-screen layout is
// computed without it; on the way out the menu goes back *after*, and Fyne's
// non-nil menu path re-lays the content out itself.
func (w *Window) applyFullScreen(on bool) {
	if on {
		w.syncMenuVisibility(true)
		w.win.SetFullScreen(true)
		return
	}
	w.win.SetFullScreen(false)
	w.syncMenuVisibility(false)
}

// syncMenuVisibility takes the menu off the window in full screen, on the
// platforms that draw it there.
//
// Measured on Windows on 2026-08-06: full screen covered the taskbar and the
// title bar, but Fyne's in-window menu strip stayed on top of the captions.
// On macOS the menu lives in the system bar, which full screen hides by
// itself, and clearing it there would remove the application menu — so this
// does nothing on macOS.
//
// The menu is the mouse route out of full screen, so the `f` key exists to
// replace it. Do not remove one without the other.
func (w *Window) syncMenuVisibility(fullScreen bool) {
	if !platform.MenuIsDrawnInWindow() {
		return
	}
	if fullScreen {
		w.win.SetMainMenu(nil)
		// Fyne's setMenuOverlay(nil) clears the menu but skips the content
		// re-layout — the re-layout sits behind an `if c.menu != nil` guard
		// (glfw/canvas.go). Left alone, the content stays shifted down by the
		// old menu height and the canvas background shows as a strip across
		// the top: the second white bar in the Windows photographs. Reclaim
		// the space explicitly; a later resize recomputes from scratch and
		// agrees, since the menu really is gone.
		c := w.win.Canvas()
		c.Content().Resize(c.Size())
		c.Content().Move(fyne.NewPos(0, 0))
		return
	}
	w.win.SetMainMenu(w.menus.menu)
}

// onForeground runs when the application comes back to the front.
func (w *Window) onForeground() {
	if w.prefs != nil && w.prefs.words != nil {
		w.prefs.words.relist()
	}
}

// OpenTranscriptDir reveals the transcript folder in the file manager.
func (w *Window) OpenTranscriptDir() {
	path := transcript.ResolveDir(w.settings.TranscriptDir)
	cmd := platform.RevealCommand(path)
	if err := exec.Command(cmd[0], cmd[1:]...).Run(); err != nil {
		slog.Error("could not open the transcript directory", "path", path, "err", err)
		w.view.SetStatus("Cannot open transcript folder: " + path)
	}
}

// --- shutdown -------------------------------------------------------------

// Shutdown quits safely even with a session open. Safe to call more than once.
//
// This is the single exit path, reached from the window closing, Quit, SIGINT
// and SIGTERM, so a live session is always closed, the audio device released
// and the transcript finished with its footer. Do not add another route that
// calls StopTranslation directly.
func (w *Window) Shutdown() {
	w.shutdownOnce.Do(func() {
		netroute.Default.OnMissing(nil)
		// The tick is signalled and never waited for. It may be parked inside
		// fyne.Do, which needs the UI goroutine — and Shutdown itself runs
		// *on* the UI goroutine, because that is the only thread AppKit lets
		// tear the window down. Waiting here deadlocked the first mid-session
		// SIGINT: the transcript footer was never written, which is precisely
		// what this path exists to guarantee. onTick no-ops instead.
		w.shuttingDown.Store(true)
		close(w.stopTick)
		guard("stopping translation during shutdown", w.StopTranslation)
		guard("stopping the caption animations", w.view.StopAnimations)
		guard("saving settings during shutdown", func() {
			if err := config.Save(w.settings); err != nil {
				slog.Error("could not save settings", "err", err)
			}
		})
		guard("releasing the audio backend", audio.ReleaseContext)
		// The goroutine count is the leak check the gate asks for: after a
		// clean shutdown it is the runtime's own housekeeping plus the main
		// goroutine — anything climbing session over session is a leak.
		slog.Info("shutdown complete", "goroutines", runtime.NumGoroutine())
		// Last, so everything above is on disk before the file goes.
		guard("closing the log file", logging.Close)
	})
}

// guard runs a shutdown step so that one failure cannot skip the rest.
func guard(what string, step func()) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("error while "+what, "panic", r)
		}
	}()
	step()
}

// processStart anchors nowSeconds, so it runs on the monotonic clock.
var processStart = time.Now()

// nowSeconds is the caption buffer's clock. Every decision it drives is a
// difference — the idle commit, the duplicate window, the line hold, the clear
// countdown — so only the rate matters, never the epoch.
//
// It used to read time.Now().UnixNano(), which is wall time: an NTP step
// mid-session moved every one of those deadlines at once, settling or holding
// text for a reason nothing on screen could explain. time.Since carries the
// monotonic reading, which no clock adjustment touches.
func nowSeconds() float64 { return time.Since(processStart).Seconds() }

// deviceLabel is the menu text for one input device.
func deviceLabel(d audio.InputDevice) string {
	return fmt.Sprintf("%s  —  %dch / %.0f Hz", strings.TrimSpace(d.Name),
		d.Channels, d.DefaultSampleRate)
}

// musicNoteShown is whether the ♪ belongs on screen: the gate is holding
// audio back from a session that is still trying. A translator that has given
// up stops sending but keeps its gate until Stop, and a gate closed at that
// moment never reopens — its Filter is no longer fed — so the ♪ stood beside
// the red dot, explaining a silence that the error already explains.
func musicNoteShown(state translator.State, gateClosed func() bool) bool {
	return state != translator.StateError && gateClosed != nil && gateClosed()
}

// gateClosed is the predicate adaptive session prep waits on: the music gate
// holding audio back, which is when a session swap cannot be heard.
//
// Nil when there is no gate, which is what makes the feature safe to leave on
// by default — with the music filter off, a swap happens exactly when it
// always did.
//
// Read from the supervisor goroutine; Gate.Closed takes the gate's own lock.
func (w *Window) gateClosed() func() bool {
	gate := w.musicGate
	if gate == nil {
		return nil
	}
	return func() bool { return gateIsClosed(gate) }
}

// gateIsClosed is Gate.Closed, indirected so a test can hold a gate shut
// without playing it a song.
var gateIsClosed = (*classify.Gate).Closed

// heldModifiers is the set of modifier keys down right now, from the desktop
// driver; none where the driver cannot say. A variable so a test can hold one.
var heldModifiers = func() fyne.KeyModifier {
	if app := fyne.CurrentApp(); app != nil {
		if d, ok := app.Driver().(desktop.Driver); ok {
			return d.CurrentKeyModifiers()
		}
	}
	return 0
}
