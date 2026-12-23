package audio

import (
	"testing"
	"time"

	"github.com/gen2brain/malgo"
)

// Device identity is the name, never the index: indexes move when a USB
// device is reconnected, which is why the settings store a name. resolveByName
// is the whole of that rule, and it is what stands between a renamed or
// unplugged device and a session with no audio at all.

func inputs() []InputDevice {
	return []InputDevice{
		{Name: "Sound Blaster X3"},
		{Name: "MacBook Pro Microphone", IsDefault: true},
		{Name: "Scarlett 2i2"},
	}
}

func TestAStoredNameWinsOverTheDefault(t *testing.T) {
	got, ok := resolveByName(inputs(), "Scarlett 2i2", "input")
	if !ok || got.Name != "Scarlett 2i2" {
		t.Fatalf("resolved %q (ok=%v), want the named device", got.Name, ok)
	}
}

// An unplugged device must not take the session down with it. Falling back to
// the default keeps captions coming from *something*.
func TestAnAbsentDeviceFallsBackToTheDefault(t *testing.T) {
	got, ok := resolveByName(inputs(), "Sound Blaster X3 (unplugged)", "input")
	if !ok || got.Name != "MacBook Pro Microphone" {
		t.Fatalf("resolved %q (ok=%v), want the system default", got.Name, ok)
	}
}

func TestNoStoredNameTakesTheDefault(t *testing.T) {
	for _, name := range []string{"", "   "} {
		got, ok := resolveByName(inputs(), name, "input")
		if !ok || got.Name != "MacBook Pro Microphone" {
			t.Errorf("name %q resolved to %q (ok=%v), want the default", name, got.Name, ok)
		}
	}
}

// Some machines report no default at all. First is better than nothing.
func TestWithNoDefaultTheFirstDeviceIsUsed(t *testing.T) {
	devices := []InputDevice{{Name: "A"}, {Name: "B"}}
	got, ok := resolveByName(devices, "missing", "input")
	if !ok || got.Name != "A" {
		t.Fatalf("resolved %q (ok=%v), want the first device", got.Name, ok)
	}
}

// The one case that is genuinely a failure, and the only one that returns
// false: the caller has to be able to tell "no audio hardware" apart from
// "not the device you asked for".
func TestNoDevicesAtAllIsTheOnlyFailure(t *testing.T) {
	if _, ok := resolveByName([]InputDevice(nil), "anything", "input"); ok {
		t.Error("resolveByName claimed a device on an empty list")
	}
}

// Playback resolves by the same rule; the generic is shared, the types are not.
func TestOutputDevicesResolveByTheSameRule(t *testing.T) {
	devices := []OutputDevice{
		{Name: "External Headphones"},
		{Name: "MacBook Pro Speakers", IsDefault: true},
	}
	if got, _ := resolveByName(devices, "External Headphones", "output"); got.Name != "External Headphones" {
		t.Errorf("resolved %q, want the named output", got.Name)
	}
	if got, _ := resolveByName(devices, "Studio Display Speakers", "output"); got.Name != "MacBook Pro Speakers" {
		t.Errorf("resolved %q, want the default output", got.Name)
	}
}

// Clipping, not wrapping. A wrap turns the loudest moment of a sentence into a
// full-scale sample of the opposite sign, which is a click — audibly worse
// than the flat top it replaces.
func TestLoudSamplesClipRatherThanWrap(t *testing.T) {
	for _, tc := range []struct {
		in   float32
		want int16
	}{
		{0, 0},
		{1, 32767},
		{-1, -32767},
		{1.5, 32767},
		{-1.5, -32768},
		{9, 32767},
		{-9, -32768},
		{0.5, 16383},
	} {
		if got := clampToInt16(tc.in); got != tc.want {
			t.Errorf("clampToInt16(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

// msOf turns the starvation and drop counters into the milliseconds the log
// reports. It is the number a user reads to answer "is this my network?", so
// a stereo device must not make it read half.
func TestByteCountsBecomeMilliseconds(t *testing.T) {
	mono := &Player{devRate: 48_000, devChan: 1}
	if got := mono.msOf(48_000 * BytesPerSample); got != 1000 {
		t.Errorf("mono: %d ms for a second of audio", got)
	}
	stereo := &Player{devRate: 48_000, devChan: 2}
	if got := stereo.msOf(48_000 * BytesPerSample * 2); got != 1000 {
		t.Errorf("stereo: %d ms for a second of audio", got)
	}
	// Before Start there is no device rate, and dividing by it would panic.
	if got := (&Player{}).msOf(1234); got != 0 {
		t.Errorf("msOf on a stopped player = %d, want 0", got)
	}
}

// --- initDevice --------------------------------------------------------------

// playbackConfig and captureConfig are the least a device needs to open; the
// rate and channel count are left to the device.
func playbackConfig() malgo.DeviceConfig {
	cfg := malgo.DefaultDeviceConfig(malgo.Playback)
	cfg.Playback.Format = malgo.FormatS16
	return cfg
}

func captureConfig() malgo.DeviceConfig {
	cfg := malgo.DefaultDeviceConfig(malgo.Capture)
	cfg.Capture.Format = malgo.FormatF32
	return cfg
}

// initDevice hands the ID it is given to the device it is opening, in the
// field that device type reads. An ID no device has must therefore fail both
// ways: put in the other direction's field, or in neither, the system's
// default opens instead and the setting is ignored without a word.
//
// It fails before any audio unit is made, so the capture half asks for no
// microphone permission.
//
// Two limits. miniaudio's null backend does not look at the ID, so on a
// machine with no real backend this fails rather than skips. And the capture
// call sites themselves (capture.go) are pinned by nothing: that needs an
// open microphone.
func TestInitDeviceAsksForTheDeviceItIsGiven(t *testing.T) {
	ctx, err := acquireContext()
	if err != nil {
		t.Skipf("no audio backend here: %v", err)
	}
	var nobody malgo.DeviceID
	copy(nobody[:], "livecap-test-no-such-device-uid")
	for name, cfg := range map[string]malgo.DeviceConfig{
		"playback": playbackConfig(),
		"capture":  captureConfig(),
	} {
		t.Run(name, func(t *testing.T) {
			device, err := initDevice(ctx.Context, cfg, nobody, malgo.DeviceCallbacks{})
			if err == nil {
				device.Uninit()
				t.Error("a device opened for an ID that no device has")
			}
		})
	}
}

// And the ID really arrives: every output listed here is opened by its own
// ID, and at least one must open. Without this a build that hands miniaudio
// an empty ID opens nothing at all, and the test above — and every other
// device test, which skip when nothing opens — is still green.
func TestInitDeviceOpensAListedOutput(t *testing.T) {
	devices := ListOutputDevices()
	if len(devices) == 0 {
		t.Skip("no output device is listed here")
	}
	ctx, err := acquireContext()
	if err != nil {
		t.Fatalf("devices are listed but the backend will not open: %v", err)
	}
	opened := 0
	for _, d := range devices {
		device, err := initDevice(ctx.Context, playbackConfig(), d.id, malgo.DeviceCallbacks{})
		if err != nil {
			t.Logf("%q does not open here: %v", d.Name, err)
			continue
		}
		device.Uninit()
		opened++
	}
	if opened == 0 {
		t.Fatalf("%d output devices are listed and none opens by its own ID", len(devices))
	}
	t.Logf("%d of %d outputs opened by ID", opened, len(devices))
}

// A player opened on the default output is really asked for audio: the ID the
// player resolved and the callbacks it built both reached the device. The
// initDevice tests above stop at the helper; with an empty ID or empty
// callbacks at the player's own call every open fails, or opens and stays
// silent, and TestAnOpenDeviceIsTheCurrentOne skips. Silence only, for under
// a second.
func TestAnOpenedPlayerIsAskedForAudio(t *testing.T) {
	if len(ListOutputDevices()) == 0 {
		t.Skip("no output device is listed here")
	}
	p := NewPlayer("", TranslatedRate)
	if _, err := p.Start(); err != nil {
		t.Fatalf("outputs are listed and the default will not open: %v", err)
	}
	defer p.Stop()
	deadline := time.Now().Add(2 * time.Second)
	for !p.callbackSeen.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the device opened and never asked for audio — the callbacks did not reach it")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
