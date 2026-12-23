package ui

import (
	"strings"
	"testing"

	"fyne.io/fyne/v2"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/platform"
)

// walk visits every item in a menu, submenu parents included — a parent is a
// visible row too, and missing one is exactly the kind of gap this checks for.
func walk(menu *fyne.Menu, visit func(*fyne.MenuItem)) {
	for _, item := range menu.Items {
		if item.IsSeparator {
			continue
		}
		visit(item)
		if item.ChildMenu != nil {
			walk(item.ChildMenu, visit)
		}
	}
}

func allItems(w *Window) []*fyne.MenuItem {
	var out []*fyne.MenuItem
	for _, menu := range w.menus.menu.Items {
		walk(menu, func(item *fyne.MenuItem) { out = append(out, item) })
	}
	return out
}

// Every menu item must either do something or say why it cannot. A nil action
// on an enabled item is a dead menu entry — except on a submenu parent, whose
// job is to open its submenu, and on the deliberately disabled status line.
func TestNoDeadMenuItems(t *testing.T) {
	w := newTestWindow(t)
	for _, item := range allItems(w) {
		if item.ChildMenu != nil || item.Disabled {
			continue
		}
		if item.Action == nil {
			t.Errorf("menu item %q is enabled but does nothing", item.Label)
		}
	}
}

// The menu bar's shape, so an item cannot quietly go missing.
func TestMenuBarContents(t *testing.T) {
	w := newTestWindow(t)
	var labels []string
	for _, item := range allItems(w) {
		labels = append(labels, item.Label)
	}
	joined := strings.Join(labels, "\n")

	for _, want := range []string{
		"Start Translating", "Stop Translating", "Clear Captions",
		"Toggle Translation (0)", "Save Transcript", "Open Transcript Folder",
		"Preferences…", "Show Direction", "Complete Phrases Only (9)",
		"Always Show Caption Box", "Show Source Text", "Full Screen",
		"Reset to Defaults", "Korean→English (1)", "English→Korean (2)",
		"Top", "Middle", "Bottom", "Audio Input", "Refresh Device List",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("menu is missing %q\ngot:\n%s", want, joined)
		}
	}
	// The Python build's font sizes and line counts, as menu items.
	for _, size := range FontSizeChoices {
		if !strings.Contains(joined, itoa(size)) {
			t.Errorf("font size %d is not in the menu", size)
		}
	}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

// find returns the item with this label, failing the test if it is absent.
func find(t *testing.T, w *Window, label string) *fyne.MenuItem {
	t.Helper()
	for _, item := range allItems(w) {
		if item.Label == label {
			return item
		}
	}
	t.Fatalf("no menu item labelled %q", label)
	return nil
}

// Every checkable item must drive its setting *and* follow it back — the tick
// and the state cannot disagree.
func TestCheckableItemsDriveAndFollowTheirSetting(t *testing.T) {
	cases := []struct {
		label string
		get   func(config.Settings) bool
	}{
		{"Save Transcript", func(s config.Settings) bool { return s.SaveTranscript }},
		{"Show Direction", func(s config.Settings) bool { return s.ShowDirectionHint }},
		{"Complete Phrases Only (9)", func(s config.Settings) bool { return s.CompletePhrasesOnly }},
		{"Always Show Caption Box", func(s config.Settings) bool { return s.FixedBox }},
		{"Show Source Text", func(s config.Settings) bool { return s.ShowSourceText }},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			w := newTestWindow(t)
			item := find(t, w, c.label)
			before := c.get(w.settings)
			if item.Checked != before {
				t.Fatalf("tick starts at %v but the setting is %v", item.Checked, before)
			}
			item.Action()
			if c.get(w.settings) == before {
				t.Fatalf("choosing %q did not change the setting", c.label)
			}
			if item.Checked != c.get(w.settings) {
				t.Errorf("tick is %v but the setting is %v", item.Checked, c.get(w.settings))
			}
			item.Action() // and back
			if c.get(w.settings) != before {
				t.Errorf("choosing it twice did not return to %v", before)
			}
		})
	}
}

// The direction items are a radio group: exactly one tick, and it follows the
// target language.
func TestDirectionItemsAreExclusive(t *testing.T) {
	w := newTestWindow(t)
	ko := find(t, w, "Korean→English (1)")
	en := find(t, w, "English→Korean (2)")

	en.Action()
	if w.settings.TargetLanguageCode != "ko" {
		t.Fatalf("English→Korean set the target to %q", w.settings.TargetLanguageCode)
	}
	if !en.Checked || ko.Checked {
		t.Errorf("ticks after EN→KO: ko=%v en=%v, want exactly one", ko.Checked, en.Checked)
	}
	ko.Action()
	if w.settings.TargetLanguageCode != "en" {
		t.Fatalf("Korean→English set the target to %q", w.settings.TargetLanguageCode)
	}
	if !ko.Checked || en.Checked {
		t.Errorf("ticks after KO→EN: ko=%v en=%v, want exactly one", ko.Checked, en.Checked)
	}
}

// Font size, line count and box position are radio groups over values.
func TestValueGroupsFollowTheSetting(t *testing.T) {
	w := newTestWindow(t)

	find(t, w, "72").Action()
	if w.settings.FontSize != 72 {
		t.Errorf("FontSize = %d", w.settings.FontSize)
	}
	if !find(t, w, "72").Checked || find(t, w, "44").Checked {
		t.Error("the font-size tick did not move")
	}

	find(t, w, "Top").Action()
	if w.settings.Position() != config.BoxTop {
		t.Errorf("position = %v", w.settings.Position())
	}
	if !find(t, w, "Top").Checked || find(t, w, "Bottom").Checked {
		t.Error("the position tick did not move")
	}
}

// Start and Stop are separate items so a mis-click cannot stop a live session,
// and they enable and disable off the session objects rather than the state —
// a start that failed leaves ERROR behind with nothing running, and Start must
// stay usable.
func TestStartAndStopEnablement(t *testing.T) {
	w := newTestWindow(t)
	start, stop := find(t, w, "Start Translating"), find(t, w, "Stop Translating")

	if start.Disabled {
		t.Error("Start is disabled with nothing running")
	}
	if !stop.Disabled {
		t.Error("Stop is enabled with nothing running")
	}

	w.failToStart("API key required — enter it in Preferences")
	if start.Disabled {
		t.Error("Start is disabled after a start that never started anything")
	}
	if stop.Disabled {
		t.Error("Stop should stay reachable in the error state, to clear it")
	}
}

// The status line reports the state and the cause, because a red dot alone is
// not actionable.
func TestStatusItemReportsStateAndCause(t *testing.T) {
	w := newTestWindow(t)
	status := find(t, w, "Status: Idle")
	if !status.Disabled {
		t.Error("the status line should not be clickable")
	}
	w.failToStart("API key is not valid")
	if !strings.Contains(status.Label, "Error") || !strings.Contains(status.Label, "API key is not valid") {
		t.Errorf("status label = %q", status.Label)
	}
}

// Clear Captions must not truncate the transcript — the same invariant the
// buffer holds, reached through the menu.
func TestClearCaptionsMenuItemKeepsWhatWasSaid(t *testing.T) {
	w := newTestWindow(t)
	w.buffer.Feed("A settled sentence.", nowSeconds())
	find(t, w, "Clear Captions").Action()
	if len(w.view.lines) != 0 {
		t.Error("the display was not cleared")
	}
	// Drained into the (absent) transcript rather than stranded on the buffer.
	if got := len(w.buffer.DrainNewCommits()); got != 0 {
		t.Errorf("%d lines were left on the buffer", got)
	}
}

// Reset restores every default, and the menu follows.
func TestResetToDefaults(t *testing.T) {
	w := newTestWindow(t)
	w.update(func(s *config.Settings) { s.FontSize = 96; s.MaxLines = 1 })
	find(t, w, "Reset to Defaults").Action()

	if w.settings.FontSize != config.Default().FontSize {
		t.Errorf("FontSize = %d after reset", w.settings.FontSize)
	}
	if !find(t, w, itoa(config.Default().FontSize)).Checked {
		t.Error("the menu tick did not follow the reset")
	}
}

// countRebuilds counts how often the menu bar is really rebuilt from here on,
// under the given platform's rule.
func countRebuilds(t *testing.T, live bool) *int {
	t.Helper()
	wasLive, wasRebuild := menuStateIsLive, rebuildMenu
	t.Cleanup(func() { menuStateIsLive, rebuildMenu = wasLive, wasRebuild })
	n := new(int)
	menuStateIsLive = func() bool { return live }
	rebuildMenu = func(*fyne.MainMenu) { *n++ }
	return n
}

// On macOS a rebuild leaks the menu it replaces (Fyne's, measured at about
// 28 KB), and the keys a user leans on all day change nothing a rebuild is
// needed for: a check mark is read from the item when the menu opens. Until
// this was pinned, every one of these presses rebuilt the menu.
func TestTheKeysDoNotRebuildTheMacMenu(t *testing.T) {
	w := newTestWindow(t)
	rebuilds := countRebuilds(t, true)
	for i := 0; i < 5; i++ {
		w.ToggleMute()
		w.ToggleCompletePhrases()
		w.SetDirectionKey(2)
		w.SetDirectionKey(1)
		w.update(func(s *config.Settings) { s.ShowSourceText = !s.ShowSourceText })
	}
	if *rebuilds != 0 {
		t.Fatalf("the menu was rebuilt %d times for changes that move no label", *rebuilds)
	}
	// And the items still say what is true, which is all the menu reads.
	if !w.menus.directions[1].Checked || w.menus.directions[2].Checked {
		t.Fatal("the direction items no longer follow the direction")
	}
	if w.menus.mute.Checked != w.muted {
		t.Fatal("the mute item no longer follows the mute")
	}
}

// A label is drawn from what the menu was built with, so a label that moves
// has to rebuild it — once, not once per sync.
func TestAChangedLabelRebuildsTheMacMenuOnce(t *testing.T) {
	w := newTestWindow(t)
	rebuilds := countRebuilds(t, true)

	w.errorDetail = "no network"
	w.syncActions()
	w.syncActions()
	if *rebuilds != 1 {
		t.Fatalf("a new status line rebuilt the menu %d times, want 1", *rebuilds)
	}
	if got := w.menus.status.Label; !strings.Contains(got, "no network") {
		t.Fatalf("status line = %q", got)
	}

	// The direction labels follow the pair in Preferences.
	w.update(func(s *config.Settings) { s.KeyFrom, s.KeyTo = "es", "en" })
	if *rebuilds != 2 {
		t.Fatalf("a new language pair left the menu rebuilt %d times, want 2", *rebuilds)
	}
	if got := w.menus.directions[1].Label; !strings.Contains(got, "Spanish") {
		t.Fatalf("direction item = %q", got)
	}
}

// Elsewhere Fyne draws the menu from what the last rebuild gave it, check
// marks included, so every sync still rebuilds.
func TestOffTheMacEverySyncRebuildsTheMenu(t *testing.T) {
	w := newTestWindow(t)
	rebuilds := countRebuilds(t, false)
	w.ToggleMute()
	w.ToggleMute()
	if *rebuilds < 2 {
		t.Fatalf("the menu was rebuilt %d times for two changes", *rebuilds)
	}
}

// The menu bar asks the platform's own rule. The three tests above all put a
// rule of their own in its place, so nothing else notices if menuStateIsLive
// is pointed at a different predicate — and platform.MenuIsDrawnInWindow has
// the same shape and answers the opposite. Nothing is stubbed here but the
// count.
func TestTheMenuBarUsesThePlatformsRule(t *testing.T) {
	w := newTestWindow(t)
	was := rebuildMenu
	t.Cleanup(func() { rebuildMenu = was })
	n := 0
	rebuildMenu = func(*fyne.MainMenu) { n++ }

	w.ToggleMute()
	w.ToggleMute()

	if live := platform.MenuStateIsLive(); live && n != 0 {
		t.Fatalf("the menu reads its state live here, and it was rebuilt %d times for two mutes", n)
	} else if !live && n < 2 {
		t.Fatalf("the menu does not read its state live here, and it was rebuilt %d times for two mutes", n)
	}
}

// The Audio Input check mark follows the setting however it changed. It was
// set only when the list was read, so a device chosen in Preferences or put
// back by Reset to Defaults left the mark on the old one until Refresh Device
// List — on every platform.
func TestTheDeviceCheckMarkFollowsTheSetting(t *testing.T) {
	w := newTestWindow(t)
	m := w.menus
	systemDefault := m.deviceMenu.Items[0]
	scarlett := fyne.NewMenuItem("Scarlett 2i2", nil)
	m.devices = append(m.devices, deviceItem{name: "Scarlett 2i2", item: scarlett})
	if !systemDefault.Checked {
		t.Fatal("the system default is not marked with no device set")
	}

	w.update(func(s *config.Settings) { s.AudioDeviceName = "Scarlett 2i2" })
	if systemDefault.Checked || !scarlett.Checked {
		t.Errorf("after choosing a device elsewhere: default %v, Scarlett %v",
			systemDefault.Checked, scarlett.Checked)
	}

	w.ResetSettings()
	if !systemDefault.Checked || scarlett.Checked {
		t.Errorf("after Reset to Defaults: default %v, Scarlett %v",
			systemDefault.Checked, scarlett.Checked)
	}
}

// Choosing a device from the menu marks it and does nothing more. It used to
// re-list the devices and rebuild the whole menu a second time — on macOS a
// second leaked menu — for an item the user had just found in the list. The
// re-listing replaces every item, so an item that is still the one marked
// shows it was not done.
func TestChoosingADeviceMarksItWithoutReListing(t *testing.T) {
	w := newTestWindow(t)
	m := w.menus
	scarlett := fyne.NewMenuItem("Scarlett 2i2", nil)
	m.devices = append(m.devices, deviceItem{name: "Scarlett 2i2", item: scarlett})

	w.chooseDevice("Scarlett 2i2")

	if !scarlett.Checked {
		t.Error("the chosen device is not marked")
	}
	if last := m.devices[len(m.devices)-1]; last.item != scarlett {
		t.Error("choosing a device re-listed every device")
	}
}

// Refresh Device List marks the device in use as soon as the list is read —
// the default or a named device. It rebuilds the menu itself, without going
// through sync, so a list read with no marks stayed unmarked until the next
// setting changed.
func TestARefreshedDeviceListMarksTheDeviceInUse(t *testing.T) {
	w := newTestWindow(t)
	m := w.menus
	was := listInputDevices
	t.Cleanup(func() { listInputDevices = was })
	listInputDevices = func() []audio.InputDevice {
		return []audio.InputDevice{{Name: "Scarlett 2i2"}, {Name: "MacBook Air Microphone"}}
	}
	labelled := func(name string) *fyne.MenuItem {
		for _, item := range m.deviceMenu.Items {
			if strings.HasPrefix(item.Label, name) {
				return item
			}
		}
		t.Fatalf("no item for %q in the device menu", name)
		return nil
	}

	m.populateDevices()
	if !m.deviceMenu.Items[0].Checked || labelled("Scarlett 2i2").Checked {
		t.Error("with no device set, the system default is not the only one marked")
	}

	w.settings.AudioDeviceName = "Scarlett 2i2"
	m.populateDevices()
	if m.deviceMenu.Items[0].Checked || !labelled("Scarlett 2i2").Checked ||
		labelled("MacBook Air Microphone").Checked {
		t.Error("with Scarlett 2i2 set, it is not the only one marked")
	}
}
