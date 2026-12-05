package audio

import "testing"

// The device a player would open now: the named one while it is there, the
// system's default otherwise — and a change of default is a different
// device, which is the whole point.
func TestTheCurrentOutputFollowsTheDefault(t *testing.T) {
	speakers := FakeOutputForTests("Speakers", 1)
	headset := FakeOutputForTests("Headset", 2)
	speakers.IsDefault = true
	got, ok := currentOf([]OutputDevice{headset, speakers}, "")
	if !ok || !got.Same(speakers) {
		t.Errorf("system default resolved to %q", got.Name)
	}
	headset.IsDefault, speakers.IsDefault = true, false
	got, _ = currentOf([]OutputDevice{headset, speakers}, "")
	if !got.Same(headset) {
		t.Errorf("after the default moved: %q", got.Name)
	}
	got, _ = currentOf([]OutputDevice{headset, speakers}, "Speakers")
	if !got.Same(speakers) {
		t.Errorf("a named device present: %q", got.Name)
	}
	got, _ = currentOf([]OutputDevice{headset}, "Speakers")
	if !got.Same(headset) {
		t.Errorf("a named device gone: %q, want the default", got.Name)
	}
	if _, ok := currentOf(nil, ""); ok {
		t.Error("no devices, and something was found")
	}
	if FakeOutputForTests("X", 1).Same(FakeOutputForTests("X", 2)) {
		t.Error("two endpoints with one name taken for the same")
	}
}

// On a real device, the player's own record of what it opened and a fresh
// look at what the setting would open agree — or a session would reopen its
// device every outputCheckEvery for ever. Every device that opens is
// checked, by name and as the system default; skips with none.
func TestAnOpenDeviceIsTheCurrentOne(t *testing.T) {
	names := []string{""}
	for _, d := range ListOutputDevices() {
		names = append(names, d.Name)
	}
	checked := 0
	for _, name := range names {
		p := NewPlayer(name, TranslatedRate)
		opened, err := p.Start()
		if err != nil {
			t.Logf("%q does not open here: %v", name, err)
			continue
		}
		cur, err := CurrentOutput(name)
		p.Stop()
		checked++
		if err != nil || !cur.Same(opened) {
			t.Errorf("setting %q: opened %q, current %q (%v) — not the same device",
				name, opened.Name, cur.Name, err)
		}
	}
	if checked == 0 {
		t.Skip("no output device opens here")
	}
	t.Logf("%d of %d settings checked", checked, len(names))
}

// Asked after shutdown — a check still out when the window closes — there is
// nothing to answer, and no backend is built to answer it.
func TestTheCurrentOutputIsNotAskedOfAClosedBackend(t *testing.T) {
	ReleaseContext()
	if _, err := CurrentOutput(""); err == nil {
		t.Error("an answer with the backend closed")
	}
	contextMu.Lock()
	built := sharedContext != nil
	contextMu.Unlock()
	if built {
		t.Error("asking built a backend")
	}
}
