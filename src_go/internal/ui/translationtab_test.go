package ui

import (
	"os"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/transcript"
)

// activeRow is the picture's marked row, 1 or 2, or 0 when neither is.
func activeRow(p *prefsDialog) int {
	for i, r := range p.pairRows {
		if r.marker.Visible() {
			return i + 1
		}
	}
	return 0
}

// openLinkedPrefs is openPrefs registered as the window's open dialog, as
// OpenPreferences does, so keys and menus reach it through adoptExternal.
func openLinkedPrefs(t *testing.T, w *Window) *prefsDialog {
	t.Helper()
	p := openPrefs(t, w)
	w.prefs = p
	t.Cleanup(func() { w.prefs = nil })
	return p
}

func pairShown(p *prefsDialog) (string, string) {
	return p.pairFrom.Selected, p.pairTo.Selected
}

// The tab opens on the pair in force, and on the old bindings by default.
func TestTheTranslationTabShowsThePairInForce(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	if from, to := pairShown(p); from != "Korean" || to != "English" {
		t.Errorf("selects show %s/%s, want Korean/English", from, to)
	}
	if got := activeRow(p); got != 1 {
		t.Errorf("row %d marked, want 1 (target en)", got)
	}
	if p.pairRows[1].from.Text != "English" || p.pairRows[1].to.Text != "Korean" {
		t.Errorf("row 2 reads %s→%s, want the reverse of row 1",
			p.pairRows[1].from.Text, p.pairRows[1].to.Text)
	}
}

// The user's example: 1 is Korean→Spanish, 2 Spanish→Korean.
func TestKoreanAndSpanishOnTheKeys(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.pairTo.SetSelected("Spanish")
	// Not applied yet: the window still has the old pair.
	if w.settings.KeyTo != "en" {
		t.Fatalf("the pair reached the window before Apply: %q", w.settings.KeyTo)
	}
	// en is not one of the new pair, so Apply leaves key 1's direction in
	// force, and the picture marks it before Apply says so.
	if got := activeRow(p); got != 1 {
		t.Errorf("row %d marked before Apply, want 1", got)
	}
	p.apply()
	s := w.settings
	if s.KeyFrom != "ko" || s.KeyTo != "es" || s.TargetLanguageCode != "es" {
		t.Errorf("applied %s/%s target %s, want ko/es target es", s.KeyFrom, s.KeyTo, s.TargetLanguageCode)
	}
	if w.view.hintText != "KO→ES" {
		t.Errorf("hint %q, want KO→ES", w.view.hintText)
	}
	if got := w.menus.directions[1].Label; got != "Korean→Spanish (1)" {
		t.Errorf("menu item 1 %q", got)
	}
	if got := w.menus.directions[2].Label; got != "Spanish→Korean (2)" {
		t.Errorf("menu item 2 %q", got)
	}
	if !w.menus.directions[1].Checked || w.menus.directions[2].Checked {
		t.Error("the menu does not check key 1")
	}

	press(t, w, '2')
	if w.settings.TargetLanguageCode != "ko" || w.view.hintText != "ES→KO" {
		t.Errorf("2 gave target %q hint %q, want ko and ES→KO",
			w.settings.TargetLanguageCode, w.view.hintText)
	}
	press(t, w, '1')
	if w.settings.TargetLanguageCode != "es" {
		t.Errorf("1 gave target %q, want es", w.settings.TargetLanguageCode)
	}
	// The pair is saved: a restart keeps it.
	loaded := config.Load()
	if loaded.KeyFrom != "ko" || loaded.KeyTo != "es" {
		t.Errorf("saved pair %s/%s", loaded.KeyFrom, loaded.KeyTo)
	}
}

// A changed pair that still contains the target keeps it, so the session is
// not restarted — but the label changed, and that is said.
func TestAPairThatKeepsTheTargetDoesNotRestart(t *testing.T) {
	w := newTestWindowWith(t, func(s *config.Settings) { s.TargetLanguageCode = "ko" })
	p := openLinkedPrefs(t, w)
	old := w.settings
	p.pairTo.SetSelected("Spanish") // ko/es; ko still in the pair, as key 2
	if got := activeRow(p); got != 2 {
		t.Errorf("row %d marked, want 2", got)
	}
	next := p.collect()
	if next.TargetLanguageCode != "ko" {
		t.Errorf("target moved to %q", next.TargetLanguageCode)
	}
	if sessionNeedsRestart(old, next) {
		t.Error("a pair change that kept the target would restart the session")
	}
	p.apply()
	if w.view.hintText != "ES→KO" {
		t.Errorf("hint %q, want ES→KO: the label changed from EN→KO", w.view.hintText)
	}
}

// A second Apply of the same pair is nothing: in particular it does not drag
// a target set by a key back to key 1.
func TestApplyingTheSamePairAgainChangesNothing(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.pairTo.SetSelected("Spanish")
	p.apply()
	press(t, w, '2') // target ko
	w.view.hintText = ""
	p.apply()
	if w.settings.TargetLanguageCode != "ko" {
		t.Errorf("a repeat Apply moved the target to %q", w.settings.TargetLanguageCode)
	}
	if w.view.hintText != "" {
		t.Errorf("a repeat Apply announced %q", w.view.hintText)
	}
}

// A target that is not in the pair — a hand-edited settings file — survives
// an Apply that does not touch the pair.
func TestAnUnchangedPairLeavesAnyTargetAlone(t *testing.T) {
	w := newTestWindowWith(t, func(s *config.Settings) { s.TargetLanguageCode = "ja" })
	p := openLinkedPrefs(t, w)
	p.fontSize.SetValue(60)
	p.apply()
	if w.settings.TargetLanguageCode != "ja" {
		t.Errorf("target %q, want ja kept", w.settings.TargetLanguageCode)
	}
	if got := activeRow(p); got != 0 {
		t.Errorf("row %d marked for a target in neither row", got)
	}
}

// Choosing the language already on the other side swaps them: a pair of one
// language is never in the working copy, even for a moment.
func TestTheSameLanguageOnBothSidesSwaps(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.pairFrom.SetSelected("English")
	if p.working.KeyFrom != "en" || p.working.KeyTo != "ko" {
		t.Errorf("pair %s/%s, want en/ko", p.working.KeyFrom, p.working.KeyTo)
	}
	if from, to := pairShown(p); from != "English" || to != "Korean" {
		t.Errorf("selects show %s/%s", from, to)
	}
	p.pairTo.SetSelected("English")
	if p.working.KeyFrom != "ko" || p.working.KeyTo != "en" {
		t.Errorf("pair %s/%s, want ko/en back", p.working.KeyFrom, p.working.KeyTo)
	}
	p.pairSwap.OnTapped()
	if p.working.KeyFrom != "en" || p.working.KeyTo != "ko" {
		t.Errorf("Swap gave %s/%s", p.working.KeyFrom, p.working.KeyTo)
	}
	if p.pairRows[0].from.Text != "English" || p.pairRows[0].to.Text != "Korean" {
		t.Errorf("the picture did not follow the swap: %s→%s",
			p.pairRows[0].from.Text, p.pairRows[0].to.Text)
	}
}

// Cancel puts back the pair and target from when the dialog opened, even
// after a key pressed under the applied pair — that key's target means
// nothing under the original pair.
func TestCancelAfterAKeyUnderAnAppliedPair(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.pairTo.SetSelected("Spanish")
	p.apply()
	press(t, w, '2') // ko, under ko/es
	press(t, w, '1') // es
	p.cancel()
	s := w.settings
	if s.KeyFrom != "ko" || s.KeyTo != "en" || s.TargetLanguageCode != "en" {
		t.Errorf("Cancel left %s/%s target %s, want ko/en target en",
			s.KeyFrom, s.KeyTo, s.TargetLanguageCode)
	}
	if s.KeyForTarget(s.TargetLanguageCode) == 0 {
		t.Error("Cancel restored a target that is neither key")
	}
}

// Under the pair Cancel restores, a key press is still kept, as before.
func TestCancelKeepsAKeyPressedUnderTheOriginalPair(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.fontSize.SetValue(60)
	p.apply()
	press(t, w, '2')
	p.cancel()
	if w.settings.TargetLanguageCode != "ko" {
		t.Errorf("Cancel undid the 2 key: target %q", w.settings.TargetLanguageCode)
	}
}

// OpenAI does not list Gujarati as an output; the tab says so for the
// provider chosen in the API tab, before Apply, and never refuses it.
func TestTheOpenAINoteFollowsTheProviderSelect(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	p.pairTo.SetSelected("Gujarati")
	if p.pairNote.Visible() {
		t.Error("a note under Gemini, which lists Gujarati")
	}
	p.provider.SetSelected(config.ProviderMenuText[config.ProviderOpenAI])
	if !p.pairNote.Visible() || !strings.Contains(p.pairNote.Text, "Gujarati") {
		t.Errorf("no Gujarati note under OpenAI: %q", p.pairNote.Text)
	}
	p.pairTo.SetSelected("Spanish")
	if p.pairNote.Visible() {
		t.Errorf("a note for Spanish, which OpenAI lists: %q", p.pairNote.Text)
	}
	p.pairFrom.SetSelected("Gujarati")
	if !p.pairNote.Visible() {
		t.Error("no note with Gujarati as key 1's source: key 2 translates into it")
	}
	p.apply()
	if w.settings.KeyFrom != "gu" {
		t.Error("the choice was refused")
	}
}

// The voice list follows the target the next Apply leaves in force, so a
// Spanish voice can be chosen in the Apply that brings Spanish in.
func TestTheVoiceListFollowsThePendingTarget(t *testing.T) {
	w := newTestWindow(t)
	p := openLinkedPrefs(t, w)
	if p.voiceSelect == nil {
		t.Skip("no voice picker")
	}
	p.pairTo.SetSelected("Spanish")
	if p.voiceTarget != "es" {
		t.Errorf("voices listed for %q, want es", p.voiceTarget)
	}
	p.pairTo.SetSelected("English")
	if p.voiceTarget != "en" {
		t.Errorf("voices listed for %q after going back, want en", p.voiceTarget)
	}
}

// Reset while the dialog is open moves the pair back, and the tab shows it.
func TestAnOutsidePairChangeReachesTheTab(t *testing.T) {
	w := newTestWindowWith(t, func(s *config.Settings) { s.KeyTo = "es"; s.TargetLanguageCode = "es" })
	p := openLinkedPrefs(t, w)
	w.update(func(s *config.Settings) { *s = config.Default() })
	if from, to := pairShown(p); from != "Korean" || to != "English" {
		t.Errorf("selects show %s/%s after Reset", from, to)
	}
	if p.working.KeyTo != "en" {
		t.Errorf("working pair kept %q", p.working.KeyTo)
	}
}

// The transcript records a change of label on its own line, whether a key or
// a pair change made it, once.
func TestTheTranscriptNotesEachDirectionChangeOnce(t *testing.T) {
	w := newTestWindow(t)
	dir := t.TempDir()
	writer := transcript.New(transcript.Options{Dir: dir})
	writer.Open(time.Now())
	w.writer = writer
	w.startedAt = time.Now()

	press(t, w, '2') // EN→KO
	press(t, w, '2') // the same again: announced, not noted
	p := openLinkedPrefs(t, w)
	p.pairTo.SetSelected("Spanish") // ko kept: ES→KO
	p.apply()
	p.apply()

	data, err := os.ReadFile(writer.Path())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for label, want := range map[string]int{"EN→KO": 1, "ES→KO": 1} {
		if got := strings.Count(text, "direction: "+label+" "); got != want {
			t.Errorf("%s noted %d times, want %d:\n%s", label, got, want, text)
		}
	}
}

// Pressing the key for the direction already in force changes nothing but
// still says which direction it is — the only feedback a bare key gets.
func TestTheSameKeyAgainReannounces(t *testing.T) {
	w := newTestWindow(t)
	press(t, w, '1')
	w.view.hintText = ""
	press(t, w, '1')
	if w.view.hintText != "KO→EN" {
		t.Errorf("hint %q after pressing 1 again, want KO→EN", w.view.hintText)
	}
}

// Reset while the dialog is open replaces the voices; the picker's choice for
// the old target must not be written back over them by the pair moving.
// (Red team, round three: Apply after Reset restored es=Monica.)
func TestResetIsNotUndoneForTheVoice(t *testing.T) {
	w := newTestWindowWith(t, func(s *config.Settings) {
		s.KeyTo, s.TargetLanguageCode = "es", "es"
		*s = s.WithVoiceFor("es", "Monica")
	})
	p := openLinkedPrefs(t, w)
	if p.voiceSelect == nil || p.voiceTarget != "es" {
		t.Fatalf("setup: voice picker for %q", p.voiceTarget)
	}
	// The voice as if listed and chosen, independent of what is installed.
	p.voiceNames = append(p.voiceNames, "Monica")
	p.voiceSamples = append(p.voiceSamples, "")
	p.voiceSelect.Options = append(p.voiceSelect.Options, "Monica")
	p.voiceSelect.SetSelectedIndex(len(p.voiceNames) - 1)
	if name, _ := p.selectedVoice(); name != "Monica" {
		t.Fatalf("setup: selected %q", name)
	}

	w.ResetSettings()
	if v := w.settings.VoiceFor("es"); v != "" {
		t.Fatalf("setup: Reset kept es=%q", v)
	}
	if got := p.collect().VoiceFor("es"); got != "" {
		t.Errorf("Apply after Reset would write es=%q back", got)
	}
	// Near-miss: with no Reset, the same pair move keeps the pick.
	w2 := newTestWindowWith(t, func(s *config.Settings) { s.KeyTo, s.TargetLanguageCode = "es", "es" })
	p2 := openLinkedPrefs(t, w2)
	p2.voiceNames = append(p2.voiceNames, "Monica")
	p2.voiceSamples = append(p2.voiceSamples, "")
	p2.voiceSelect.Options = append(p2.voiceSelect.Options, "Monica")
	p2.voiceSelect.SetSelectedIndex(len(p2.voiceNames) - 1)
	p2.pairTo.SetSelected("English")
	if got := p2.collect().VoiceFor("es"); got != "Monica" {
		t.Errorf("an unapplied es pick was lost when the pair moved: %q", got)
	}
}

// The OpenAI note on the tab in view is laid out, not just marked visible.
// (Red team, round three: it was 0x0 until the tab was left and re-entered.)
func TestTheOpenAINoteIsLaidOutOnTheTabInView(t *testing.T) {
	w := newTestWindowWith(t, func(s *config.Settings) { s.Provider = config.ProviderOpenAI })
	w.win.Resize(fyne.NewSize(1280, 800))
	w.OpenPreferences()
	p := w.prefs
	t.Cleanup(func() { p.dialog.Hide() })
	for i, item := range p.tabs.Items {
		if item.Text == "Translation" {
			p.tabs.SelectIndex(i)
		}
	}
	if p.pairNote.Visible() {
		t.Fatal("setup: a note before Gujarati was chosen")
	}
	p.pairTo.SetSelected("Gujarati")
	if !p.pairNote.Visible() || p.pairNote.Size().Height <= 0 {
		t.Errorf("note visible=%v size %v", p.pairNote.Visible(), p.pairNote.Size())
	}
}

// The picture paints. A canvas.Rectangle with a nil fill crashed the software
// painter (image.Uniform of nil), and nothing else in the suite paints the tab.
func TestTheTranslationTabPaints(t *testing.T) {
	w := newTestWindow(t)
	p := openPrefs(t, w)
	win := test.NewWindow(p.pairBox)
	t.Cleanup(win.Close)
	win.Resize(fyne.NewSize(prefsWidth-32, 330))
	if img := win.Canvas().Capture(); img.Bounds().Dx() == 0 {
		t.Error("nothing painted")
	}
}
