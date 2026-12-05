package audio

import (
	"testing"
	"time"
)

// openWithoutDevice makes a player look open to Fault and onPlayback, with no
// hardware: the state a running device callback would see.
func openWithoutDevice(t *testing.T, at time.Time) *Player {
	t.Helper()
	p := NewPlayer("", TranslatedRate)
	p.devRate, p.devChan = 48_000, 2
	p.active.Store(&playState{ring: newPlayRing(48_000 * 4), blockBytes: 4})
	p.lastCallback.Store(at.UnixNano())
	return p
}

func TestNothingOpenIsNoFault(t *testing.T) {
	p := NewPlayer("", TranslatedRate)
	p.onDeviceStop()
	if f := p.Fault(time.Now().Add(time.Hour)); f != "" {
		t.Errorf("a player that never opened reports %q", f)
	}
}

// The device stopping by itself — unplugged, invalidated — is a fault.
func TestADeviceThatStopsByItselfIsAFault(t *testing.T) {
	now := time.Now()
	p := openWithoutDevice(t, now)
	if f := p.Fault(now); f != "" {
		t.Fatalf("a healthy device reports %q", f)
	}
	p.onDeviceStop()
	if f := p.Fault(now); f != "the output device stopped" {
		t.Errorf("after the device stopped: %q", f)
	}
}

// The stop notification that Stop itself causes is not.
func TestStoppingTheDeviceOurselvesIsNoFault(t *testing.T) {
	now := time.Now()
	p := openWithoutDevice(t, now)
	p.closing.Store(true)
	p.onDeviceStop()
	if p.deviceStopped.Load() {
		t.Error("our own stop was recorded as the device stopping")
	}
	if f := p.Fault(now.Add(time.Minute)); f != "" {
		t.Errorf("a player being stopped reports %q", f)
	}
}

// Some platforms say nothing when a device goes: it just stops asking.
func TestADeviceThatStopsAskingIsAFault(t *testing.T) {
	start := time.Now()
	p := openWithoutDevice(t, start)
	if f := p.Fault(start.Add(PlayStallSeconds*time.Second - time.Millisecond)); f != "" {
		t.Errorf("just inside the limit: %q", f)
	}
	stalled := start.Add(PlayStallSeconds*time.Second + time.Millisecond)
	if f := p.Fault(stalled); f != "the output device stopped asking for audio" {
		t.Errorf("past the limit: %q", f)
	}

	// A callback is the device alive again.
	p.lastCallback.Store(time.Now().Add(-time.Minute).UnixNano())
	if p.Fault(time.Now()) == "" {
		t.Fatal("a minute without a callback is not a fault")
	}
	out := make([]byte, 960*4)
	p.onPlayback(out, nil, 960)
	if f := p.Fault(time.Now()); f != "" {
		t.Errorf("after a callback: %q", f)
	}
}

// What the device actually took is counted, so a log can tell speech that
// was played from speech that arrived and went nowhere.
func TestPlayedAudioIsCounted(t *testing.T) {
	r := newPlayRing(1000)
	r.Write(make([]byte, 300))
	dst := make([]byte, 200)
	r.Read(dst)
	r.Read(dst) // 100 real, 100 padding
	if got := r.Played(); got != 300 {
		t.Errorf("played %d bytes, want 300", got)
	}
	r.Write(make([]byte, 400))
	r.Clear()
	r.Read(dst)
	if got := r.Played(); got != 300 {
		t.Errorf("cleared audio counted as played: %d", got)
	}
}

// The stop notification is wired to the device: without it a device that
// goes away on a platform that does say so is only caught by the stall.
func TestTheDeviceIsOpenedWithTheStopNotification(t *testing.T) {
	p := openWithoutDevice(t, time.Now())
	cb := p.callbacks()
	if cb.Data == nil || cb.Stop == nil {
		t.Fatal("the device would be opened without its callbacks")
	}
	cb.Stop()
	if p.Fault(time.Now()) == "" {
		t.Error("the stop notification does not reach Fault")
	}
}
