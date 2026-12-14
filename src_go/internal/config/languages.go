package config

import "strings"

// Language is one language the captions can be translated into, and that the
// number keys can be bound to.
//
// The Live API's TranslationConfig has no source-language field — the model
// detects what is spoken. A direction is therefore a target language plus a
// label: "Korean→Spanish" sends target "es", and English speech arriving
// under it still comes out in Spanish.
type Language struct {
	// Code is the bare BCP-47 code the API takes. Never region-qualified:
	// the API rejects "en-US", a second after setupComplete, so it looks like
	// an SDK fault (spikes/RESULTS.md).
	Code string
	// Name is the English name, for menus and the Translation tab. English
	// because UI strings are, and because an ASCII name renders in any font.
	Name string
	// Short is the overlay label part: "KO" in "KO→ES".
	Short string
	// OpenAIOutput says whether OpenAI documents this as an output language
	// of gpt-realtime-translate. Gujarati is listed as input only; it was
	// measured to translate into Gujarati anyway, with spelling mistakes.
	// Used for a note in Preferences, never to refuse a choice.
	OpenAIOutput bool
}

// Languages is every language a key can be bound to. Each entry is a claim
// that it works, measured on both providers with spikes/l2_languages; adding
// one means a row here and a run there (LANGUAGE_PAIR_PLAN.md).
var Languages = []Language{
	{Code: "ko", Name: "Korean", Short: "KO", OpenAIOutput: true},
	{Code: "en", Name: "English", Short: "EN", OpenAIOutput: true},
	{Code: "es", Name: "Spanish", Short: "ES", OpenAIOutput: true},
	{Code: "gu", Name: "Gujarati", Short: "GU", OpenAIOutput: false},
}

// Key 1's direction by default. Key 2 is the reverse. These reproduce the
// bindings that were fixed in code until 1.18.0, so a settings file written
// before then behaves exactly as it did.
const (
	DefaultKeyFrom = "ko"
	DefaultKeyTo   = "en"
)

// normaliseCode is a code as the table spells it: trimmed and lower-cased,
// so a hand-edited "EN" or " en" is still English.
func normaliseCode(code string) string { return strings.ToLower(strings.TrimSpace(code)) }

// LanguageFor returns the table's entry for a code, and whether there is one.
func LanguageFor(code string) (Language, bool) {
	c := normaliseCode(code)
	for _, l := range Languages {
		if l.Code == c {
			return l, true
		}
	}
	return Language{}, false
}

// shortFor is the overlay part for any code: the table's, or the code itself
// upper-cased for a target outside the table (a hand-edited "ja" → "JA").
func shortFor(code string) string {
	if l, ok := LanguageFor(code); ok {
		return l.Short
	}
	c := strings.TrimSpace(code)
	if c == "" {
		return "?"
	}
	return strings.ToUpper(c)
}

// nameFor is the menu name for any code, falling back as shortFor does.
func nameFor(code string) string {
	if l, ok := LanguageFor(code); ok {
		return l.Name
	}
	return shortFor(code)
}

// KeyTarget is the target language a number key selects: key 1 translates
// into KeyTo, key 2 back into KeyFrom. Any other key has none.
func (s Settings) KeyTarget(key int) string {
	switch key {
	case 1:
		return s.KeyTo
	case 2:
		return s.KeyFrom
	}
	return ""
}

// keyFromTo is a key's direction as (from, to).
func (s Settings) keyFromTo(key int) (from, to string) {
	if key == 2 {
		return s.KeyTo, s.KeyFrom
	}
	return s.KeyFrom, s.KeyTo
}

// DirectionMenuText is a key's direction for the menu: "Korean→Spanish". No
// spaces around the arrow — Fyne draws "A → B" as an arrow and a replacement
// glyph (spike F2).
func (s Settings) DirectionMenuText(key int) string {
	from, to := s.keyFromTo(key)
	return nameFor(from) + "→" + nameFor(to)
}

// ActiveKey is the key whose target is in force: 1, 2, or 0 when the target
// is neither (a hand-edited settings file).
func (s Settings) ActiveKey() int { return s.KeyForTarget(s.TargetLanguageCode) }

// KeyForTarget is the key that selects a target, or 0.
func (s Settings) KeyForTarget(target string) int {
	switch normaliseCode(target) {
	case normaliseCode(s.KeyTo):
		return 1
	case normaliseCode(s.KeyFrom):
		return 2
	}
	return 0
}

// DirectionLabel is the overlay text for the direction in force: "KO→ES" when
// the target is key 1's, "ES→KO" when it is key 2's, and "→JA" for a target
// that belongs to neither.
func (s Settings) DirectionLabel() string {
	key := s.ActiveKey()
	if key == 0 {
		return "→" + shortFor(s.TargetLanguageCode)
	}
	from, to := s.keyFromTo(key)
	return shortFor(from) + "→" + shortFor(to)
}

// clampPair forces the key pair to two different languages in the table,
// spelled as the table spells them, or the default pair. It respells a known
// target but never moves it to another language. No log line: this runs on
// every update.
func (s *Settings) clampPair() {
	from, okFrom := LanguageFor(s.KeyFrom)
	to, okTo := LanguageFor(s.KeyTo)
	if !okFrom || !okTo || from.Code == to.Code {
		s.KeyFrom, s.KeyTo = DefaultKeyFrom, DefaultKeyTo
		return
	}
	s.KeyFrom, s.KeyTo = from.Code, to.Code
	// A known target is respelled the table's way, so a hand-edited "EN" is
	// what key 1 compares against and what the API is sent as "en". An
	// unknown one ("ja") is left exactly as it is.
	if l, ok := LanguageFor(s.TargetLanguageCode); ok {
		s.TargetLanguageCode = l.Code
	}
}
