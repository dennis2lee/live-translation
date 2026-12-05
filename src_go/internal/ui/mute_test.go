package ui

import (
	"strings"
	"testing"

	"github.com/dennis2lee/live-translation/src_go/internal/config"
)

// lastVolume is the gain the player is actually running at.
func lastVolume(t *testing.T, f *fakeSpeaker) float64 {
	t.Helper()
	history := f.volumeHistory()
	if len(history) == 0 {
		t.Fatal("the player was never given a volume")
	}
	return history[len(history)-1]
}

func TestMuteSilencesThePlayer(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	player := factory.last()

	w.ToggleMute()

	if !w.muted {
		t.Error("m did not mute")
	}
	if got := lastVolume(t, player); got != 0 {
		t.Errorf("gain after mute = %v, want 0", got)
	}
}

// Muting opens the output device afresh, while nothing can be heard: a device
// gone quiet in a way nothing can see is back by the unmute (1.17; pressing m
// twice used to change nothing). Unmuting does not reopen — that would clip
// the first word back.
func TestMuteReopensTheDeviceAndUnmuteDoesNot(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	first := factory.last()

	w.ToggleMute()
	if _, stops := first.counts(); stops != 1 {
		t.Errorf("the old device was stopped %d times on mute, want 1", stops)
	}
	if factory.count() != 2 || w.player.Load() == nil {
		t.Fatalf("built %d players and kept %v, want a fresh one playing", factory.count(), w.player.Load() != nil)
	}
	if got := lastVolume(t, factory.last()); got != 0 {
		t.Errorf("the reopened device plays at %v while muted", got)
	}

	w.ToggleMute()
	if factory.count() != 2 {
		t.Errorf("unmute reopened the device: %d players built", factory.count())
	}
}

func TestPressingMTwiceRestoresTheVolume(t *testing.T) {
	w, factory := speakingWindow(t)
	w.settings.SpeechVolume = 0.6
	w.startPlayer()
	player := factory.last()

	w.ToggleMute()
	w.ToggleMute()

	if w.muted {
		t.Error("the second m did not unmute")
	}
	// The device was reopened on mute; the volume is the new one's.
	_ = player
	if got := lastVolume(t, factory.last()); got != 0.6 {
		t.Errorf("gain after unmute = %v, want the settings volume 0.6", got)
	}
}

// A session that starts while muted stays muted, or m would quietly undo itself
// at every stop and start.
func TestAPlayerStartedWhileMutedIsSilent(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	w.ToggleMute()

	w.stopPlayer()
	w.startPlayer()

	if got := lastVolume(t, factory.last()); got != 0 {
		t.Errorf("a player opened while muted runs at %v, want 0", got)
	}
}

// The slider moves the volume that unmuting will restore, and nothing else.
// Reading Settings.SpeechVolume directly here is what would break it.
func TestMovingTheVolumeWhileMutedStaysSilent(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	w.ToggleMute()
	player := factory.last() // muting reopened the device

	next := w.settings
	next.SpeechVolume = 0.3
	w.applySettings(next)

	if got := lastVolume(t, player); got != 0 {
		t.Errorf("gain = %v after moving the slider while muted, want 0", got)
	}

	w.ToggleMute()
	if got := lastVolume(t, player); got != 0.3 {
		t.Errorf("gain after unmute = %v, want the new volume 0.3", got)
	}
}

// Muting before anything is playing must not panic, and must still be in force
// when a player does appear.
func TestMuteWithNoPlayerRunning(t *testing.T) {
	w, factory := speakingWindow(t)

	w.ToggleMute()
	w.startPlayer()

	if got := lastVolume(t, factory.last()); got != 0 {
		t.Errorf("gain = %v, want 0 — the mute was set before the player existed", got)
	}
}

// --- the dot's mute half ---------------------------------------------------

// Unmuted, the dot is what it has always been: one colour, decided by the
// session state alone.
func TestAnUnmutedDotIsOneColour(t *testing.T) {
	for _, i := range []Indicator{IndicatorIdle, IndicatorBusy, IndicatorLive, IndicatorError} {
		left, right := dotHalves(i, false)
		if left != right {
			t.Errorf("%s unmuted: halves differ (%v vs %v), want one colour", i, left, right)
		}
		if want := dotColour(i); right != want {
			t.Errorf("%s unmuted: dot = %v, want %v", i, right, want)
		}
	}
}

// Muting is a second fact about the session, so it takes the half the status
// is not using. The status half must go on saying exactly what it said before.
func TestMutingColoursOnlyTheLeftHalf(t *testing.T) {
	for _, i := range []Indicator{IndicatorIdle, IndicatorBusy, IndicatorLive, IndicatorError} {
		left, right := dotHalves(i, true)
		if left != colourMuted {
			t.Errorf("%s muted: left half = %v, want the mute red %v", i, left, colourMuted)
		}
		if want := dotColour(i); right != want {
			t.Errorf("%s muted: right half = %v, want the unchanged status %v", i, right, want)
		}
	}
}

// A muted live session and a broken one must not be the same red on the same
// dot, or muting would look like a failure.
func TestTheMuteRedIsNotTheErrorRed(t *testing.T) {
	if colourMuted == colourError {
		t.Fatal("the mute half and the error dot are the same colour")
	}
	mutedLive, _ := dotHalves(IndicatorLive, true)
	if mutedLive == dotColour(IndicatorError) {
		t.Error("a muted live session paints the error colour")
	}
}

// m has to leave something on screen. The notice it prints scrolls away; a
// session muted ten minutes ago must still be readable from the box.
func TestMutingShowsOnTheDot(t *testing.T) {
	w, _ := speakingWindow(t)
	w.startPlayer()

	if w.view.Muted() {
		t.Fatal("setup: the dot started muted")
	}
	w.ToggleMute()
	if !w.view.Muted() {
		t.Error("m muted the sound but not the dot")
	}
	w.ToggleMute()
	if w.view.Muted() {
		t.Error("m unmuted the sound but left the dot red")
	}
}

// The renderer draws the split. Centre-left and centre-right are the two
// halves; a corner is outside the disc and must stay transparent, or the dot
// would be a square.
func TestTheDotIsDrawnAsASplitDisc(t *testing.T) {
	v := NewCaptionView(config.Default())
	v.indicator = IndicatorLive
	r := &captionRenderer{view: v}

	const n = 32
	leftPix := r.dotPixel(n/4, n/2, n, n)
	rightPix := r.dotPixel(3*n/4, n/2, n, n)
	corner := r.dotPixel(0, 0, n, n)

	if corner.A != 0 {
		t.Errorf("the dot's corner is painted (alpha %d) — it is a square, not a disc", corner.A)
	}
	if leftPix.A == 0 || rightPix.A == 0 {
		t.Fatalf("the dot's middle is transparent: left %v right %v", leftPix, rightPix)
	}
	if leftPix != rightPix {
		t.Errorf("unmuted halves differ: %v vs %v", leftPix, rightPix)
	}

	v.muted = true
	leftPix = r.dotPixel(n/4, n/2, n, n)
	rightPix = r.dotPixel(3*n/4, n/2, n, n)
	if leftPix == rightPix {
		t.Fatal("muted, the dot is still one colour")
	}
	if leftPix.R != colourMuted.R || leftPix.G != colourMuted.G || leftPix.B != colourMuted.B {
		t.Errorf("left half = %v, want the mute red", leftPix)
	}
	live := dotColour(IndicatorLive)
	if rightPix.R != live.R || rightPix.G != live.G || rightPix.B != live.B {
		t.Errorf("right half = %v, want the live green", rightPix)
	}
}

// The pulse is the dot's, not one half's. A red half holding still against a
// breathing green one reads as two indicators that happen to touch.
func TestThePulseDimsBothHalves(t *testing.T) {
	v := NewCaptionView(config.Default())
	v.indicator = IndicatorBusy
	v.muted = true
	v.dotAlpha = 0.5
	r := &captionRenderer{view: v}

	const n = 32
	left := r.dotPixel(n/4, n/2, n, n)
	right := r.dotPixel(3*n/4, n/2, n, n)
	if left.A == 0xFF || right.A == 0xFF {
		t.Fatalf("the pulse did not reach the dot: left %v right %v", left, right)
	}
	if left.A != right.A {
		t.Errorf("halves pulse apart: left alpha %d, right alpha %d", left.A, right.A)
	}
}

// m mutes the translation whether or not speech is on: the room sees nothing
// and the dot says so.
func TestMuteWorksWithSpeechOff(t *testing.T) {
	w := newTestWindow(t)
	if w.settings.SpeakTranslation {
		t.Fatal("setup: speech is on")
	}
	w.ToggleMute()
	if !w.muted || !w.view.Muted() {
		t.Errorf("muted %v, dot %v", w.muted, w.view.Muted())
	}
	w.ToggleMute()
	if w.muted || w.view.Muted() {
		t.Errorf("unmuted: muted %v, dot %v", w.muted, w.view.Muted())
	}
}

// While muted no caption reaches the screen, though the buffer — which also
// feeds the transcript — goes on taking them. Unmuting shows what is said
// from then on, not what piled up while muted.
func TestMuteHidesTheCaptions(t *testing.T) {
	w := newTestWindow(t)
	w.onTargetText(" Good morning everyone.")
	w.pushLines()
	if len(w.view.lines) == 0 {
		t.Fatal("setup: nothing on screen")
	}
	w.ToggleMute()
	if len(w.view.lines) != 0 {
		t.Error("captions stayed on screen when muted")
	}
	w.onTargetText(" Said while muted.")
	w.pushLines()
	if len(w.view.lines) != 0 {
		t.Error("a caption reached the screen while muted")
	}
	if len(w.buffer.DisplayLines()) == 0 {
		t.Error("the buffer stopped taking captions, so the transcript would have a hole")
	}
	w.ToggleMute()
	if len(w.view.lines) != 0 {
		t.Error("what was said while muted arrived all at once on unmuting")
	}
	w.onTargetText(" And now we continue.")
	w.pushLines()
	got := ""
	for _, l := range w.view.lines {
		got += l.Text
	}
	if !strings.Contains(got, "continue") || strings.Contains(got, "muted") {
		t.Errorf("after unmuting the screen shows %q", got)
	}
}

// The source line is captions too.
func TestMuteHidesTheSourceText(t *testing.T) {
	w := newTestWindow(t)
	w.ToggleMute()
	cb := w.translatorCallbacks()
	cb.OnSource("안녕하세요")
	if w.view.source != "" {
		t.Errorf("source line %q while muted", w.view.source)
	}
}

// Turning speech off does not lift the mute — it mutes the captions as well —
// and turning speech back on while muted stays silent.
func TestTurningSpeechOffKeepsTheMute(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	w.ToggleMute()

	off := w.settings
	off.SpeakTranslation = false
	w.applySettings(off)
	if !w.muted || !w.view.Muted() {
		t.Fatal("turning speech off lifted the translation mute")
	}

	on := w.settings
	on.SpeakTranslation = true
	w.applySettings(on)
	if got := lastVolume(t, factory.last()); got != 0 {
		t.Errorf("speech turned back on while muted plays at %v", got)
	}
}

// Muting flushes what the player has queued, both ways: nothing more is heard
// after a mute, and nothing queued silently delays what comes after.
func TestMuteFlushesThePlayer(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	before := factory.last()
	w.ToggleMute()
	w.ToggleMute()
	// The mute's flush on the device that was playing, the unmute's on the
	// one muting reopened.
	after := factory.last()
	before.mu.Lock()
	after.mu.Lock()
	defer before.mu.Unlock()
	defer after.mu.Unlock()
	if before == after || before.flushes != 1 || after.flushes != 1 {
		t.Errorf("flushes %d then %d for a mute and an unmute, want one each", before.flushes, after.flushes)
	}
}

// The notices say what happened, in the words the room will read.
func TestMuteNotices(t *testing.T) {
	w := newTestWindow(t)
	w.ToggleMute()
	if w.notice != "Translation muted — press m to unmute" {
		t.Errorf("mute notice %q", w.notice)
	}
	w.ToggleMute()
	if w.notice != "Translation unmuted" {
		t.Errorf("unmute notice %q", w.notice)
	}
}

// fakeVoice records what the window asks a local voice to do.
type fakeVoice struct {
	said    []string
	clears  int
	failing int
	name    string
}

func (f *fakeVoice) Say(text string) { f.said = append(f.said, text) }
func (f *fakeVoice) SetVoice(string) {}
func (f *fakeVoice) Voice() string   { return f.name }
func (f *fakeVoice) Clear()          { f.clears++ }
func (f *fakeVoice) Stop()           {}
func (f *fakeVoice) Failing() int    { return f.failing }

// Nothing said while muted is spoken — not during the mute, and not on the
// unmute, when clearing the screen settles the half-sentence said while muted
// into a line (the red team's fourth round: 5.8 s of muted speech played).
// The voice is also cleared both ways, which abandons the line in flight.
func TestALocalVoiceSpeaksNothingFromTheMute(t *testing.T) {
	w := newTestWindow(t)
	v := &fakeVoice{}
	w.voice = v
	w.ToggleMute()
	w.onTargetText(" This was said. While muted, and")
	w.onTargetText(" half of this one")
	w.ToggleMute()
	if len(v.said) != 0 {
		t.Errorf("spoke %q from the muted stretch", v.said)
	}
	if v.clears != 2 {
		t.Errorf("%d voice clears for a mute and an unmute, want 2", v.clears)
	}
	w.onTargetText(" After the mute.")
	w.recordNewLines()
	w.buffer.Flush()
	w.recordNewLines()
	if len(v.said) == 0 {
		t.Error("nothing was spoken after unmuting")
	}
	w.voice = nil
}

// Muting silences before it flushes, so nothing written between the two is
// heard; unmuting flushes before it restores the volume, so nothing current
// written between them is thrown away.
func TestMuteOrdersVolumeAndFlushByDirection(t *testing.T) {
	w, factory := speakingWindow(t)
	w.startPlayer()
	p := factory.last()
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
	w.ToggleMute()
	q := factory.last() // muting reopened the device, silent from the start
	q.mu.Lock()
	q.calls = nil
	q.mu.Unlock()
	w.ToggleMute()
	p.mu.Lock()
	q.mu.Lock()
	defer p.mu.Unlock()
	defer q.mu.Unlock()
	if got := strings.Join(p.calls, ","); got != "volume,flush" {
		t.Errorf("mute: calls %v, want volume then flush", p.calls)
	}
	if got := strings.Join(q.calls, ","); got != "flush,volume" {
		t.Errorf("unmute: calls %v, want flush then volume", q.calls)
	}
}
