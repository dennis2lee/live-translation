package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A file written by 1.17.0 has no key_from or key_to. It must load as the
// bindings that were fixed in code, with its own target kept.
func TestAnOlderSettingsFileKeepsTheOldKeys(t *testing.T) {
	dir := t.TempDir()
	defer SetSettingsDirForTests(dir)()

	old := `{"font_size": 42, "target_language_code": "ko"}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	got := Load()
	if got.KeyFrom != "ko" || got.KeyTo != "en" || got.TargetLanguageCode != "ko" {
		t.Errorf("loaded pair %s→%s, target %s", got.KeyFrom, got.KeyTo, got.TargetLanguageCode)
	}
	if got.DirectionLabel() != "EN→KO" {
		t.Errorf("label %q", got.DirectionLabel())
	}
}

func TestThePairSurvivesSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	defer SetSettingsDirForTests(dir)()

	s := Default()
	s.KeyFrom, s.KeyTo, s.TargetLanguageCode = "gu", "es", "es"
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	got := Load()
	if got.KeyFrom != "gu" || got.KeyTo != "es" || got.TargetLanguageCode != "es" {
		t.Errorf("round trip gave %s→%s, target %s", got.KeyFrom, got.KeyTo, got.TargetLanguageCode)
	}
}

// A hand-edited target in another casing is respelled, so its own key
// recognises it and the API gets a bare lower-case code. An unknown one is
// left alone. (Red team, round three.)
func TestAKnownTargetIsRespelled(t *testing.T) {
	s := Default()
	s.TargetLanguageCode = " EN"
	if got := s.Clamped().TargetLanguageCode; got != "en" {
		t.Errorf("target %q, want en", got)
	}
	s.TargetLanguageCode = "ja"
	if got := s.Clamped().TargetLanguageCode; got != "ja" {
		t.Errorf("unknown target became %q", got)
	}
}
