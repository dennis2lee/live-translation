package ui

import (
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/dennis2lee/live-translation/src_go/internal/config"
)

// The Translation tab chooses the language pair the number keys switch
// between: key 1's direction, with key 2 always its reverse. Design and red
// team: LANGUAGE_PAIR_PLAN.md.
//
// The state lives in p.working.KeyFrom/KeyTo and nowhere else. Fyne's
// Select.SetSelected fires OnChanged every time, programmatic or not, so a
// swap that sets the other Select re-enters, and setting From then To passes
// through From == To; setPair is the one writer, behind pairSetting.

// pairRow is one key's row of the picture.
type pairRow struct {
	key      *canvas.Text
	keyFrame *canvas.Rectangle
	from, to *canvas.Text
	arrow    *arrowShape
	marker   *canvas.Circle
}

// translationTab builds the tab.
func (p *prefsDialog) translationTab() fyne.CanvasObject {
	names := make([]string, len(config.Languages))
	for i, l := range config.Languages {
		names[i] = l.Name
	}
	p.pairFrom = widget.NewSelect(names, func(name string) {
		if p.pairSetting {
			return
		}
		code := languageCode(name)
		from, to := p.working.KeyFrom, p.working.KeyTo
		if code == to {
			to = from // the same language on both sides means: swap them
		}
		p.setPair(code, to)
	})
	p.pairTo = widget.NewSelect(names, func(name string) {
		if p.pairSetting {
			return
		}
		code := languageCode(name)
		from, to := p.working.KeyFrom, p.working.KeyTo
		if code == from {
			from = to
		}
		p.setPair(from, code)
	})
	p.pairSwap = widget.NewButton("Swap", func() {
		p.setPair(p.working.KeyTo, p.working.KeyFrom)
	})

	for i := range p.pairRows {
		p.pairRows[i] = newPairRow(i + 1)
	}
	picture := container.NewVBox(p.pairRows[0].object(), p.pairRows[1].object())
	frame := canvas.NewRectangle(theme.Color(theme.ColorNameInputBackground))
	frame.CornerRadius = 8

	explain := widget.NewLabel("The language spoken is detected, not chosen: each key sets the " +
		"language the captions come out in. Key 2 is always the reverse of key 1, and the " +
		"marked row is the direction the next Apply leaves in force.")
	explain.Wrapping = fyne.TextWrapWord
	p.pairNote = widget.NewLabel("")
	p.pairNote.Wrapping = fyne.TextWrapWord
	p.pairNote.Hide()

	keyRow := container.NewHBox(widget.NewLabelWithStyle("Key 1", fyne.TextAlignLeading,
		fyne.TextStyle{Bold: true}), p.pairFrom, newArrowShape(), p.pairTo, p.pairSwap)

	p.pairBox = container.NewVBox(keyRow,
		container.NewStack(frame, container.NewPadded(picture)),
		explain, p.pairNote)
	p.setPair(p.working.KeyFrom, p.working.KeyTo)
	return p.pairBox
}

// setPair is the one place the pair changes in the dialog: the working copy,
// both Selects, the picture, the OpenAI note and the voice list follow it.
func (p *prefsDialog) setPair(from, to string) { p.movePair(from, to, true) }

// movePair is setPair, saying whether the voice picked for the old target is
// kept. An outside change that replaced the voices themselves — Reset — must
// not have the picker's stale choice written back over it (red team, round
// three); showFields passes false then.
func (p *prefsDialog) movePair(from, to string, keepVoice bool) {
	if p.pairSetting {
		return
	}
	p.pairSetting = true
	defer func() { p.pairSetting = false }()

	p.working.KeyFrom, p.working.KeyTo = from, to
	if p.pairFrom != nil {
		p.pairFrom.SetSelected(languageName(from))
		p.pairTo.SetSelected(languageName(to))
	}
	p.refreshPairPicture()
	p.refreshPairNote()
	// The Output tab offers voices for the language the next Apply will leave
	// in force, so a Spanish voice can be chosen in the same Apply that
	// brings Spanish in. A voice picked for the old target is kept under it.
	if p.voiceSelect != nil {
		if next := p.targetAfterApply(); !sameCode(next, p.voiceTarget) {
			if keepVoice {
				name, _ := p.selectedVoice()
				p.working = p.working.WithVoiceFor(p.voiceTarget, name)
			}
			p.loadVoices(next)
		}
	}
}

// targetAfterApply is the target the next Apply leaves in force — the one
// rule collect and the picture share.
//
// The pair is compared with the one in force, not with the working copy:
// the working copy already holds the new pair by the time Apply runs. An
// unchanged pair never moves the target, so a hand-edited "ja" survives an
// Apply that only changed the font size. A changed pair keeps the target if
// it is still one of the two, and otherwise takes key 1's.
func (p *prefsDialog) targetAfterApply() string {
	s, applied := p.working, p.win.settings
	if sameCode(s.KeyFrom, applied.KeyFrom) && sameCode(s.KeyTo, applied.KeyTo) {
		return s.TargetLanguageCode
	}
	if s.KeyForTarget(s.TargetLanguageCode) != 0 {
		return s.TargetLanguageCode
	}
	return s.KeyTo
}

// refreshPairPicture redraws both rows from the working pair, marking the
// row whose direction the next Apply leaves in force: accent colour, bold,
// and a dot — not colour alone.
func (p *prefsDialog) refreshPairPicture() {
	if p.pairRows[0] == nil {
		return
	}
	s := p.working
	s.TargetLanguageCode = p.targetAfterApply()
	active := s.ActiveKey()
	for i, row := range p.pairRows {
		key := i + 1
		from, to := s.KeyFrom, s.KeyTo
		if key == 2 {
			from, to = to, from
		}
		row.set(languageName(from), languageName(to), key == active)
	}
}

// refreshPairNote says when the provider chosen in the API tab — before
// Apply, so it follows that tab — does not document one of the languages as
// an output. It never refuses the choice: OpenAI was measured to translate
// into Gujarati, with spelling mistakes.
func (p *prefsDialog) refreshPairNote() {
	if p.pairNote == nil {
		return
	}
	var off []string
	if p.selectedProvider() == config.ProviderOpenAI {
		for _, code := range []string{p.working.KeyFrom, p.working.KeyTo} {
			if l, ok := config.LanguageFor(code); ok && !l.OpenAIOutput {
				off = append(off, l.Name)
			}
		}
	}
	if len(off) == 0 {
		p.pairNote.SetText("")
		p.pairNote.Hide()
	} else {
		name := strings.Join(off, " or ")
		p.pairNote.SetText("OpenAI does not list " + name + " as an output language. It " +
			"translated into " + name + " in a test, with spelling mistakes; Gemini does list it.")
		p.pairNote.Show()
	}
	// Showing a label refreshes the label, not the box: a VBox skips hidden
	// children when it lays out, so the note stayed 0x0 on the tab in view
	// until the tab was left and re-entered (red team, round three — the
	// voice note's bug, again).
	if p.pairBox != nil {
		p.pairBox.Refresh()
	}
}

// languageName and languageCode convert between the table's code and the
// name the Selects show.
func languageName(code string) string {
	if l, ok := config.LanguageFor(code); ok {
		return l.Name
	}
	return code
}

func languageCode(name string) string {
	for _, l := range config.Languages {
		if l.Name == name {
			return l.Code
		}
	}
	return ""
}

func sameCode(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// --- the picture ----------------------------------------------------------

const (
	pairKeySize  = 34
	pairNameWide = 110
)

func newPairRow(key int) *pairRow {
	r := &pairRow{
		key:      canvas.NewText(string(rune('0'+key)), theme.Color(theme.ColorNameForeground)),
		keyFrame: canvas.NewRectangle(color.Transparent),
		from:     canvas.NewText("", theme.Color(theme.ColorNameForeground)),
		to:       canvas.NewText("", theme.Color(theme.ColorNameForeground)),
		arrow:    newArrowShape(),
		marker:   canvas.NewCircle(theme.Color(theme.ColorNamePrimary)),
	}
	r.key.TextStyle.Bold = true
	r.key.Alignment = fyne.TextAlignCenter
	r.keyFrame.StrokeWidth = 2
	r.keyFrame.CornerRadius = 6
	return r
}

// object lays the row out: marker, key cap, from, arrow, to.
func (r *pairRow) object() fyne.CanvasObject {
	keyCap := container.NewGridWrap(fyne.NewSize(pairKeySize, pairKeySize),
		container.NewStack(r.keyFrame, container.NewCenter(r.key)))
	dot := container.NewGridWrap(fyne.NewSize(14, pairKeySize),
		container.NewCenter(container.NewGridWrap(fyne.NewSize(10, 10), r.marker)))
	name := func(t *canvas.Text) fyne.CanvasObject {
		return container.NewGridWrap(fyne.NewSize(pairNameWide, pairKeySize),
			container.NewVBox(layoutSpacer(), t, layoutSpacer()))
	}
	return container.NewHBox(dot, keyCap, name(r.from), r.arrow, name(r.to))
}

// set shows one direction, marked or not.
func (r *pairRow) set(from, to string, active bool) {
	ink := theme.Color(theme.ColorNameForeground)
	if active {
		ink = theme.Color(theme.ColorNamePrimary)
	}
	for _, t := range []*canvas.Text{r.key, r.from, r.to} {
		t.Color = ink
		t.TextStyle.Bold = active || t == r.key
	}
	r.from.Text, r.to.Text = from, to
	r.keyFrame.StrokeColor = ink
	r.arrow.setColor(ink)
	if active {
		r.marker.Show()
	} else {
		r.marker.Hide()
	}
	for _, o := range []fyne.CanvasObject{r.key, r.keyFrame, r.from, r.to, r.marker} {
		o.Refresh()
	}
}

func layoutSpacer() fyne.CanvasObject {
	s := canvas.NewRectangle(color.Transparent)
	s.SetMinSize(fyne.NewSize(1, 6))
	return s
}

// arrowShape is a drawn arrow: a shaft and a two-stroke head. Drawn rather
// than typed, because the "→" glyph is the one Fyne mangles beside spaces.
type arrowShape struct {
	widget.BaseWidget
	shaft, upper, lower *canvas.Line
}

func newArrowShape() *arrowShape {
	ink := theme.Color(theme.ColorNameForeground)
	a := &arrowShape{shaft: canvas.NewLine(ink), upper: canvas.NewLine(ink), lower: canvas.NewLine(ink)}
	for _, l := range []*canvas.Line{a.shaft, a.upper, a.lower} {
		l.StrokeWidth = 2
	}
	a.ExtendBaseWidget(a)
	return a
}

func (a *arrowShape) setColor(c color.Color) {
	for _, l := range []*canvas.Line{a.shaft, a.upper, a.lower} {
		l.StrokeColor = c
		l.Refresh()
	}
}

func (a *arrowShape) CreateRenderer() fyne.WidgetRenderer { return &arrowRenderer{a: a} }

type arrowRenderer struct{ a *arrowShape }

func (r *arrowRenderer) MinSize() fyne.Size { return fyne.NewSize(56, pairKeySize) }

func (r *arrowRenderer) Layout(size fyne.Size) {
	y, x0, x1 := size.Height/2, float32(8), size.Width-8
	r.a.shaft.Position1, r.a.shaft.Position2 = fyne.NewPos(x0, y), fyne.NewPos(x1, y)
	r.a.upper.Position1, r.a.upper.Position2 = fyne.NewPos(x1-8, y-6), fyne.NewPos(x1, y)
	r.a.lower.Position1, r.a.lower.Position2 = fyne.NewPos(x1-8, y+6), fyne.NewPos(x1, y)
}

func (r *arrowRenderer) Refresh() {
	r.Layout(r.a.Size())
	for _, l := range r.Objects() {
		l.Refresh()
	}
}

func (r *arrowRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.a.shaft, r.a.upper, r.a.lower}
}

func (r *arrowRenderer) Destroy() {}
