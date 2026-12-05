package audio

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// A running player says, once a minute, how the minute went — the arrival
// gaps, the device's own gaps, the dry-outs and anything dropped — so a log
// from a PC that sounded choppy says which of the causes it was.
func TestThePlayerReportsEachMinute(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))

	const bps = TranslatedRate * BytesPerSample
	p := NewPlayer("", TranslatedRate)
	p.devRate, p.devChan = TranslatedRate, 1
	// A big enough ring that nothing is dropped.
	st := &playState{ring: newPlayRing(bps * 120), blockBytes: BytesPerSample}

	start := time.Now()
	at := start
	stalled := false
	for at.Sub(start) < PlayReportEvery {
		st.ring.Write(make([]byte, bps/4))
		p.noteArrival(at, st)
		at = at.Add(250 * time.Millisecond)
		if !stalled && at.Sub(start) > 20*time.Second {
			at = at.Add(1500 * time.Millisecond) // a pause in arrival mid-minute
			stalled = true
		}
	}
	if buf.Len() != 0 {
		t.Fatalf("reported before a minute: %s", buf.String())
	}
	p.dryOuts.Add(4)
	st.ring.Write(make([]byte, bps/4))
	p.noteArrival(at, st)
	line := buf.String()
	// A pause in arrival is the service quiet between sentences as often as
	// not: reported, not a warning.
	for _, want := range []string{"msg=playback", "level=INFO", "max_arrival_gap_ms=1750",
		"dry_outs=4", "dropped_ms=0", "max_callback_gap_ms=0"} {
		if !strings.Contains(line, want) {
			t.Errorf("report %q lacks %s", line, want)
		}
	}

	// The next minute starts from zero, and the device held up in it is a
	// warning.
	buf.Reset()
	cb := at.UnixNano()
	for _, wait := range []time.Duration{0, 20, 20, 150, 20} {
		cb += int64(wait * time.Millisecond)
		p.noteCallback(cb)
	}
	next := at
	for at.Sub(next) <= PlayReportEvery {
		at = at.Add(250 * time.Millisecond)
		p.noteArrival(at, st)
	}
	line = buf.String()
	for _, want := range []string{"level=WARN", "max_arrival_gap_ms=250", "dry_outs=0", "max_callback_gap_ms=150"} {
		if !strings.Contains(line, want) {
			t.Errorf("second minute %q lacks %s", line, want)
		}
	}

	// And the one after that does not carry the device's gap over.
	buf.Reset()
	next = at
	for at.Sub(next) <= PlayReportEvery {
		at = at.Add(250 * time.Millisecond)
		p.noteArrival(at, st)
	}
	if line = buf.String(); !strings.Contains(line, "level=INFO") || !strings.Contains(line, "max_callback_gap_ms=0") {
		t.Errorf("third minute %q", line)
	}
}

// The wait before the first ask after Start is the device starting up, not a
// break.
func TestTheDeviceStartingIsNoGap(t *testing.T) {
	p := NewPlayer("", TranslatedRate)
	p.lastCallback.Store(time.Now().Add(-time.Second).UnixNano())
	p.noteCallback(time.Now().UnixNano())
	if got := p.callbackGap.Load(); got != 0 {
		t.Errorf("the first ask counted a gap of %v", time.Duration(got))
	}
	p.noteCallback(time.Now().Add(30 * time.Millisecond).UnixNano())
	if got := time.Duration(p.callbackGap.Load()); got < 25*time.Millisecond {
		t.Errorf("the second ask's gap is %v", got)
	}
}

// The device callback counts each time the queue runs dry while playing.
func TestRunningDryIsCounted(t *testing.T) {
	const bps = TranslatedRate * BytesPerSample
	p := NewPlayer("", TranslatedRate)
	p.devRate, p.devChan = TranslatedRate, 1
	st := &playState{ring: newPlayRing(bps * 2), blockBytes: BytesPerSample, prebuffer: bps / 50}
	p.active.Store(st)
	out := make([]byte, bps*PlayCallbackMS/1000)
	frames := uint32(len(out) / BytesPerSample)
	for range 2 {
		st.ring.Write(make([]byte, bps/10)) // 100 ms, then nothing
		for range 10 {
			p.onPlayback(out, nil, frames)
		}
	}
	if got := p.dryOuts.Load(); got != 2 {
		t.Errorf("counted %d dry-outs, want 2", got)
	}
}
