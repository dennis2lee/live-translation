package ui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/platform"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

// menuBar owns the native menu and the items whose state has to be kept in
// step with the settings.
//
// Preferences is declared in the Settings menu but does not appear there: Fyne
// recognises the label and hoists the item into the application menu with ⌘,
// attached, which is where the Python build puts it. Spike F2 concluded that no
// such hook existed, and was wrong — it never created a Preferences item, so
// there was nothing for Fyne to hoist.
type menuBar struct {
	win  *Window
	menu *fyne.MainMenu

	start          *fyne.MenuItem
	stop           *fyne.MenuItem
	status         *fyne.MenuItem
	saveTranscript *fyne.MenuItem
	mute           *fyne.MenuItem
	directionHint  *fyne.MenuItem
	completeOnly   *fyne.MenuItem
	fixedBox       *fyne.MenuItem
	sourceText     *fyne.MenuItem
	fullscreen     *fyne.MenuItem

	// directions is keyed by number key, 1 and 2: their labels follow the
	// pair set in Preferences→Translation.
	directions map[int]*fyne.MenuItem
	positions  map[config.BoxPosition]*fyne.MenuItem
	fontSizes  map[int]*fyne.MenuItem
	lineCounts map[int]*fyne.MenuItem

	deviceMenu *fyne.Menu
	// devices pairs each item in deviceMenu with the device name it chooses,
	// "" for the system default, so sync can move the check mark. A slice,
	// not a map: two devices may share a name, and both are the setting.
	devices []deviceItem

	// builtLabels is what sync last rebuilt the menu with. See sync.
	built       bool
	builtLabels string
}

func newMenuBar(w *Window) *menuBar {
	m := &menuBar{
		win:        w,
		directions: map[int]*fyne.MenuItem{},
		positions:  map[config.BoxPosition]*fyne.MenuItem{},
		fontSizes:  map[int]*fyne.MenuItem{},
		lineCounts: map[int]*fyne.MenuItem{},
	}

	// --- Translate ---
	m.start = fyne.NewMenuItem("Start Translating", w.StartTranslation)
	m.start.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyR, Modifier: fyne.KeyModifierShortcutDefault}
	// Two separate items rather than one toggle, so a mis-click cannot stop a
	// live session. The 0 key toggles for people who want that.
	m.stop = fyne.NewMenuItem("Stop Translating", w.StopTranslation)
	clear := fyne.NewMenuItem("Clear Captions", w.ClearCaptions)
	toggle := fyne.NewMenuItem("Toggle Translation (0)", w.ToggleTranslation)
	// The m key's menu twin, and its fallback wherever a key cannot get
	// through — an input method holding the key, a focused widget.
	m.mute = fyne.NewMenuItem("Mute Translation (m, Space)", w.ToggleMute)

	m.saveTranscript = fyne.NewMenuItem("Save Transcript", func() {
		w.update(func(s *config.Settings) { s.SaveTranscript = !s.SaveTranscript })
	})
	openDir := fyne.NewMenuItem("Open Transcript Folder", w.OpenTranscriptDir)

	m.status = fyne.NewMenuItem("Status: Idle", nil)
	m.status.Disabled = true

	translate := fyne.NewMenu("Translate",
		m.start, m.stop,
		fyne.NewMenuItemSeparator(),
		clear, toggle, m.mute,
		fyne.NewMenuItemSeparator(),
		m.saveTranscript, openDir,
		fyne.NewMenuItemSeparator(),
		m.status,
	)

	// --- Settings ---
	var directionItems []*fyne.MenuItem
	for _, key := range []int{1, 2} {
		k := key
		item := fyne.NewMenuItem(directionItemLabel(w.settings, k), func() { w.SetDirectionKey(k) })
		m.directions[k] = item
		directionItems = append(directionItems, item)
	}
	directionMenu := fyne.NewMenuItem("Direction", nil)
	directionMenu.ChildMenu = fyne.NewMenu("", directionItems...)

	m.directionHint = fyne.NewMenuItem("Show Direction", func() {
		w.update(func(s *config.Settings) { s.ShowDirectionHint = !s.ShowDirectionHint })
	})

	var sizeItems []*fyne.MenuItem
	for _, size := range FontSizeChoices {
		size := size
		item := fyne.NewMenuItem(fmt.Sprint(size), func() {
			w.update(func(s *config.Settings) { s.FontSize = size })
		})
		m.fontSizes[size] = item
		sizeItems = append(sizeItems, item)
	}
	sizeMenu := fyne.NewMenuItem("Font Size", nil)
	sizeMenu.ChildMenu = fyne.NewMenu("", sizeItems...)

	// The lower part of the screen is often covered by something else, so the
	// box can be moved rather than only resized.
	var positionItems []*fyne.MenuItem
	for _, position := range []config.BoxPosition{config.BoxTop, config.BoxCenter, config.BoxBottom} {
		p := position
		item := fyne.NewMenuItem(config.BoxPositionMenuText[p], func() {
			w.update(func(s *config.Settings) { s.BoxPosition = string(p) })
		})
		m.positions[p] = item
		positionItems = append(positionItems, item)
	}
	positionMenu := fyne.NewMenuItem("Caption Position", nil)
	positionMenu.ChildMenu = fyne.NewMenu("", positionItems...)

	var lineItems []*fyne.MenuItem
	for _, n := range LineCountChoices {
		n := n
		item := fyne.NewMenuItem(fmt.Sprint(n), func() {
			w.update(func(s *config.Settings) { s.MaxLines = n })
		})
		m.lineCounts[n] = item
		lineItems = append(lineItems, item)
	}
	linesMenu := fyne.NewMenuItem("Caption Lines", nil)
	linesMenu.ChildMenu = fyne.NewMenu("", lineItems...)

	// A USB interface can be plugged or unplugged at any time. The list is
	// read when the menu is built and again on Refresh Device List — not
	// each time the menu opens, which Fyne gives no hook for.
	m.deviceMenu = fyne.NewMenu("")
	deviceMenu := fyne.NewMenuItem("Audio Input", nil)
	deviceMenu.ChildMenu = m.deviceMenu

	refreshDevices := fyne.NewMenuItem("Refresh Device List", func() {
		m.populateDevices()
		m.menu.Refresh()
	})

	m.completeOnly = fyne.NewMenuItem("Complete Phrases Only (9)", func() {
		w.ToggleCompletePhrases()
	})
	m.fixedBox = fyne.NewMenuItem("Always Show Caption Box", func() {
		w.update(func(s *config.Settings) { s.FixedBox = !s.FixedBox })
	})
	m.sourceText = fyne.NewMenuItem("Show Source Text", func() {
		w.update(func(s *config.Settings) { s.ShowSourceText = !s.ShowSourceText })
	})
	m.fullscreen = fyne.NewMenuItem("Full Screen", func() {
		w.setFullScreen(!w.settings.Fullscreen)
	})

	prefs := fyne.NewMenuItem("Preferences…", w.OpenPreferences)
	prefs.Shortcut = &desktop.CustomShortcut{KeyName: fyne.KeyComma, Modifier: fyne.KeyModifierShortcutDefault}
	reset := fyne.NewMenuItem("Reset to Defaults", w.ResetSettings)

	settings := fyne.NewMenu("Settings",
		prefs,
		fyne.NewMenuItemSeparator(),
		directionMenu, m.directionHint,
		fyne.NewMenuItemSeparator(),
		sizeMenu, positionMenu, linesMenu,
		fyne.NewMenuItemSeparator(),
		deviceMenu, refreshDevices,
		fyne.NewMenuItemSeparator(),
		m.completeOnly, m.fixedBox, m.sourceText, m.fullscreen,
		fyne.NewMenuItemSeparator(),
		reset,
	)

	help := fyne.NewMenu("Help", fyne.NewMenuItem("About "+AppName, w.ShowAbout))

	m.menu = fyne.NewMainMenu(translate, settings, help)
	m.populateDevices()
	return m
}

type deviceItem struct {
	name string
	item *fyne.MenuItem
}

// populateDevices fills the submenu with the detected input devices. The
// check mark is sync's: set here once, it stayed on the old device after a
// change from Preferences or Reset until the list was next refreshed.
func (m *menuBar) populateDevices() {
	w := m.win
	items := []*fyne.MenuItem{
		fyne.NewMenuItem("System Default Input", func() { w.chooseDevice("") }),
	}
	m.devices = []deviceItem{{name: "", item: items[0]}}

	devices := listInputDevices()
	if len(devices) == 0 {
		none := fyne.NewMenuItem("(no input device found)", nil)
		none.Disabled = true
		items = append(items, fyne.NewMenuItemSeparator(), none)
	} else {
		items = append(items, fyne.NewMenuItemSeparator())
		for _, dev := range devices {
			name := dev.Name
			item := fyne.NewMenuItem(deviceLabel(dev), func() { w.chooseDevice(name) })
			m.devices = append(m.devices, deviceItem{name: name, item: item})
			items = append(items, item)
		}
	}
	m.deviceMenu.Items = items
	m.syncDevices()
}

func (m *menuBar) syncDevices() {
	for _, d := range m.devices {
		d.item.Checked = d.name == m.win.settings.AudioDeviceName
	}
}

// sync brings every checkable item and label into line with the settings.
func (m *menuBar) sync() {
	w := m.win
	s := w.settings

	// Keyed off the session objects, not the state: a start that failed leaves
	// ERROR behind with nothing running, and Start must stay usable.
	running := w.translator != nil || w.capture != nil
	m.start.Disabled = running
	m.stop.Disabled = !running && w.state != translator.StateError

	label := statusText[w.state]
	if label == "" {
		label = "Idle"
	}
	if w.errorDetail != "" {
		label += " (" + w.errorDetail + ")"
	}
	m.status.Label = "Status: " + label

	m.saveTranscript.Checked = s.SaveTranscript
	m.mute.Checked = w.muted
	m.directionHint.Checked = s.ShowDirectionHint
	m.completeOnly.Checked = s.CompletePhrasesOnly
	m.fixedBox.Checked = s.FixedBox
	m.sourceText.Checked = s.ShowSourceText
	m.fullscreen.Checked = s.Fullscreen

	// Relabelled here rather than rebuilt: MainMenu.Refresh re-sets the native
	// menu, as it already does for the status line above.
	active := s.ActiveKey()
	for key, item := range m.directions {
		item.Label = directionItemLabel(s, key)
		item.Checked = key == active
	}
	for position, item := range m.positions {
		item.Checked = position == s.Position()
	}
	for size, item := range m.fontSizes {
		item.Checked = size == s.FontSize
	}
	for n, item := range m.lineCounts {
		item.Checked = n == s.MaxLines
	}
	m.syncDevices()

	// Rebuilt only when a label has moved, where the platform allows it.
	//
	// On macOS every MainMenu.Refresh leaks the menu it replaces: Fyne 2.8.0
	// never releases the top-level NSMenuItem it allocates for each menu
	// (completeDarwinMenu), so the whole tree under it stays, and never frees
	// the C strings it builds the items from. Measured: 600 rebuilds left
	// 33 350 NSMenuItems and 67 000 C strings behind, about 28 KB a time, and
	// this ran on every m, 1, 2, 9 and f, and several times per Start.
	// Check marks and enabled states need no rebuild there, so what is left
	// is the status line and the direction labels: a few times an hour.
	labels := m.status.Label
	for _, key := range []int{1, 2} {
		if item := m.directions[key]; item != nil {
			labels += "\n" + item.Label
		}
	}
	if menuStateIsLive() && m.built && labels == m.builtLabels {
		return
	}
	m.built, m.builtLabels = true, labels
	rebuildMenu(m.menu)
}

// Indirected for the tests: which platform's rule applies, how often the menu
// is really rebuilt, and which input devices the menu lists.
var (
	listInputDevices = audio.ListInputDevices
	menuStateIsLive  = platform.MenuStateIsLive
	rebuildMenu      = func(menu *fyne.MainMenu) { menu.Refresh() }
)

// directionItemLabel is a direction menu item: "Korean→Spanish (1)".
func directionItemLabel(s config.Settings, key int) string {
	return fmt.Sprintf("%s (%d)", s.DirectionMenuText(key), key)
}

// syncActions is the Window-side name, so the call sites read like the Python
// build's.
func (w *Window) syncActions() {
	if w.menus != nil {
		w.menus.sync()
	}
}

// chooseDevice stores devices by name, not index — indexes change on USB
// reconnect.
func (w *Window) chooseDevice(name string) {
	if name == w.settings.AudioDeviceName {
		return
	}
	// The check mark moves in sync, which update reaches. Re-listing the
	// devices and rebuilding here as well cost a second rebuild — on macOS a
	// leaked menu — for an item the user had just found in the list.
	w.update(func(s *config.Settings) { s.AudioDeviceName = name })
}
