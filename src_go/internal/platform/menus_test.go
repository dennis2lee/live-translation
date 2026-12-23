package platform

import "testing"

// Only macOS reads the state live. Saying so of a platform that does not
// would leave its check marks showing what they showed at start-up.
func TestOnlyTheMacMenuReadsItsStateLive(t *testing.T) {
	for goos, want := range map[string]bool{"darwin": true, "windows": false, "linux": false} {
		if got := menuStateIsLiveFor(goos); got != want {
			t.Errorf("%s: %v, want %v", goos, got, want)
		}
	}
}

// The exported answer is the rule applied to the platform that is running.
// The UI tests all stub it and the test above checks only the rule, so
// without this MenuStateIsLive could answer anything: "always" freezes the
// check marks everywhere but the Mac, and "never" quietly puts back the
// rebuild on every key that the skip was written to remove.
func TestMenuStateIsLiveAsksTheRunningPlatform(t *testing.T) {
	defer func() { goosOverride = "" }()
	for goos, want := range map[string]bool{"darwin": true, "windows": false, "linux": false} {
		goosOverride = goos
		if got := MenuStateIsLive(); got != want {
			t.Errorf("on %s: %v, want %v", goos, got, want)
		}
	}
}
