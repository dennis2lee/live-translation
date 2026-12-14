package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"
)

// tabsOf builds every tab the dialog shows, in the order show() builds them.
func tabsOf(t *testing.T) []struct {
	name string
	obj  fyne.CanvasObject
} {
	t.Helper()
	w := newTestWindow(t)
	p := openPrefs(t, w)
	var out []struct {
		name string
		obj  fyne.CanvasObject
	}
	for _, item := range p.tabItems() {
		out = append(out, struct {
			name string
			obj  fyne.CanvasObject
		}{item.Text, item.Content})
	}
	return out
}

// The dialog is exactly as large as its largest tab, so a single overgrown tab
// makes every other one sit in a window far bigger than it needs.
//
// Before the split, Audio wanted 668 px of height and Vocabulary 884 px of
// width against a 640x520 dialog: two of the six tabs did not fit, and the
// other four were shown in a window sized for tabs they had nothing to do with.
// This is the check that stops that happening again quietly.
func TestNoTabOverflowsTheDialog(t *testing.T) {
	for _, c := range tabsOf(t) {
		m := c.obj.MinSize()
		t.Logf("%-11s %4.0f x %4.0f", c.name, m.Width, m.Height)
		if m.Width > float32(prefsWidth) {
			t.Errorf("%s needs %.0f px of width, dialog is %d", c.name, m.Width, prefsWidth)
		}
		if m.Height > float32(prefsContentHeight) {
			t.Errorf("%s needs %.0f px of height, content area is %d",
				c.name, m.Height, prefsContentHeight)
		}
	}
}

// A label that is not told to wrap asks for its whole text on one line, and one
// such label set the width of the entire dialog. Both offenders are named here
// because the failure is silent: the dialog simply grows.
func TestLongLabelsWrap(t *testing.T) {
	w := newTestWindow(t)
	p := openPrefs(t, w)

	for _, c := range []struct {
		name string
		obj  fyne.CanvasObject
	}{
		{"Words", p.vocabularyTab()},
		{"API", p.connectionTab()},
	} {
		if got := c.obj.MinSize().Width; got > float32(prefsWidth) {
			t.Errorf("%s is %.0f px wide — a label is missing Wrapping", c.name, got)
		}
	}
}

// The tab bar has to fit too. Seven labels in a row is the trade the split
// makes, and a bar wider than the dialog is how that trade goes wrong — Fyne
// does not shrink labels, it overflows them into a menu the user has to find.
//
// This also checks prefsChrome, which is otherwise a guess: the assembled tabs
// minus the tallest tab is what the bar actually costs.
func TestTheAssembledTabsFitTheDialog(t *testing.T) {
	w := newTestWindow(t)
	p := openPrefs(t, w)
	tabs := container.NewAppTabs(p.tabItems()...)
	m := tabs.MinSize()
	t.Logf("assembled tabs %.0f x %.0f (dialog %d x %d)", m.Width, m.Height, prefsWidth, prefsHeight)

	if m.Width > float32(prefsWidth) {
		t.Errorf("the tab bar and its widest tab need %.0f px, dialog is %d", m.Width, prefsWidth)
	}
	if m.Height > float32(prefsHeight) {
		t.Errorf("the tabs need %.0f px of height, dialog is %d", m.Height, prefsHeight)
	}
}

// overflowShown reports whether the tab bar has pushed tabs into Fyne's "…"
// menu: the bar's one button with an icon and no text, visible.
func overflowShown(t *testing.T, tabs *container.AppTabs) bool {
	t.Helper()
	var walk func(objs []fyne.CanvasObject) bool
	walk = func(objs []fyne.CanvasObject) bool {
		for _, o := range objs {
			if b, ok := o.(*widget.Button); ok && b.Text == "" && b.Icon != nil {
				return b.Visible()
			}
			if c, ok := o.(*fyne.Container); ok && walk(c.Objects) {
				return true
			}
		}
		return false
	}
	return walk(test.WidgetRenderer(tabs).Objects())
}

// The bar of the dialog itself, laid out at the size the dialog gives it.
// AppTabs.MinSize does not count tabs it has moved into the "…" menu, so the
// assembled-tabs test above cannot see an overflow — this one can: nine tabs
// overflowed at 600 px.
func TestTheRealDialogShowsEveryTab(t *testing.T) {
	w := newTestWindow(t)
	w.win.Resize(fyne.NewSize(1280, 800))
	w.OpenPreferences()
	p := w.prefs
	t.Cleanup(func() { p.dialog.Hide() })
	if p.tabs.Size().Width <= 0 {
		t.Fatal("setup: the dialog did not lay its tabs out")
	}
	t.Logf("tab bar laid out at %.0f px", p.tabs.Size().Width)
	if overflowShown(t, p.tabs) {
		t.Errorf("tabs overflow into the … menu at %.0f px", p.tabs.Size().Width)
	}

	// Near-miss: one tab title made long enough to overflow, so the check
	// above is known to see an overflow when there is one.
	last := p.tabs.Items[len(p.tabs.Items)-1]
	last.Text = "Behaviour and everything else besides"
	p.tabs.Refresh()
	if !overflowShown(t, p.tabs) {
		t.Error("near-miss: a far wider bar did not overflow, so the check sees nothing")
	}
}
