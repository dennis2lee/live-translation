package tts

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// The real shape of `say -v '?'`, including the two hard cases: a name with
// spaces and nested parentheses, and a language with no region.
const voiceList = `Albert              en_US    # Hello! My name is Albert.
Alice               it_IT    # Ciao! Mi chiamo Alice.
Bad News            en_US    # Hello! My name is Bad News.
Eddy (English (US)) en_US    # Hello! My name is Eddy.
Eddy (Korean (South Korea)) ko_KR    # 안녕하세요. 제 이름은 Eddy입니다.
Yuna                ko_KR    # 안녕하세요. 제 이름은 Yuna입니다.
`

func TestParsingTheVoiceList(t *testing.T) {
	got := parseVoiceList(voiceList)
	if len(got) != 6 {
		t.Fatalf("parsed %d voices, want 6: %+v", len(got), got)
	}
	// A name is not the first field: it can hold spaces and parentheses, and
	// `say -v` wants it back in full.
	want := map[string]string{
		"Albert":                      "en_US",
		"Bad News":                    "en_US",
		"Eddy (English (US))":         "en_US",
		"Eddy (Korean (South Korea))": "ko_KR",
		"Yuna":                        "ko_KR",
	}
	byName := map[string]string{}
	for _, v := range got {
		byName[v.Name] = v.Language
	}
	for name, lang := range want {
		if byName[name] != lang {
			t.Errorf("voice %q: language %q, want %q", name, byName[name], lang)
		}
	}
	for _, v := range got {
		if v.Sample == "" {
			t.Errorf("voice %q has no sample sentence — Preview would have nothing to say", v.Name)
		}
	}
}

func TestParsingIgnoresProse(t *testing.T) {
	got := parseVoiceList("some tool printed a warning here\n\nAlbert  en_US  # Hi.\n")
	if len(got) != 1 || got[0].Name != "Albert" {
		t.Errorf("parsed %+v, want just Albert", got)
	}
}

func TestVoicesAreFilteredByTargetLanguage(t *testing.T) {
	voices := parseVoiceList(voiceList)
	var en, ko int
	for _, v := range voices {
		if v.Matches("en") {
			en++
		}
		if v.Matches("ko") {
			ko++
		}
	}
	if en != 3 || ko != 2 {
		t.Errorf("en=%d ko=%d, want 3 and 2", en, ko)
	}
	// The setting is a bare code and the list a locale; a region-qualified
	// target must still match rather than filtering the list to nothing.
	if !(Voice{Language: "en_GB"}).Matches("en-US") {
		t.Error("en_GB did not match target en-US")
	}
	if (Voice{Language: "en_US"}).Matches("ko") {
		t.Error("en_US matched target ko")
	}
}

// say acts on [[…]] rather than reading it aloud — measured. The text being
// spoken is a translation from a remote model, so it is data, and data must
// not be able to retune the voice the user chose.
func TestEmbeddedCommandsAreStrippedBeforeSpeaking(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"[[pbas 20]] hello", "hello"},
		{"before [[rate 400]] after", "before   after"},
		{"unterminated [[pbas 20", "unterminated"},
		{"[[volm 0]]", ""},
		{"ordinary text", "ordinary text"},
	} {
		if got := sanitize(tc.in); got != tc.want {
			t.Errorf("sanitize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReadingBackAWAV(t *testing.T) {
	body := []byte{1, 0, 2, 0, 3, 0}
	var w []byte
	w = append(w, "RIFF"...)
	w = binary.LittleEndian.AppendUint32(w, uint32(36+len(body)))
	w = append(w, "WAVEfmt "...)
	w = binary.LittleEndian.AppendUint32(w, 16)
	w = binary.LittleEndian.AppendUint16(w, 1)
	w = binary.LittleEndian.AppendUint16(w, 1)
	w = binary.LittleEndian.AppendUint32(w, Rate)
	w = binary.LittleEndian.AppendUint32(w, Rate*2)
	w = binary.LittleEndian.AppendUint16(w, 2)
	w = binary.LittleEndian.AppendUint16(w, 16)
	w = append(w, "data"...)
	w = binary.LittleEndian.AppendUint32(w, uint32(len(body)))
	w = append(w, body...)

	pcm, rate, err := pcmFromWAV(w)
	if err != nil {
		t.Fatal(err)
	}
	if rate != Rate {
		t.Errorf("rate %d, want %d", rate, Rate)
	}
	if string(pcm) != string(body) {
		t.Errorf("pcm %v, want %v", pcm, body)
	}
	if _, _, err := pcmFromWAV([]byte("not a wav at all")); err == nil {
		t.Error("garbage parsed as a WAV")
	}
}

// --- the speaker -----------------------------------------------------------

// fakeSynth returns n milliseconds of audio per call and records what it was
// asked to say.
func fakeSynth(ms int, said *[]string, mu *sync.Mutex, fail error) func(context.Context, string, string) ([]byte, error) {
	return func(_ context.Context, voice, text string) ([]byte, error) {
		mu.Lock()
		*said = append(*said, voice+"|"+text)
		mu.Unlock()
		if fail != nil {
			return nil, fail
		}
		return make([]byte, ms*Rate/1000*2), nil
	}
}

func TestTheSpeakerSpeaksQueuedLinesInOrder(t *testing.T) {
	var mu sync.Mutex
	var said []string
	var got []byte
	s := newSpeakerWith("Yuna", func(b []byte) {
		mu.Lock()
		got = append(got, b...)
		mu.Unlock()
	}, fakeSynth(50, &said, &mu, nil))
	defer s.Stop()

	s.Say("one")
	s.Say("two")
	waitFor(t, func() bool {
		spoken, _, _ := s.Stats()
		return spoken == 2
	}, "two lines to be spoken")

	mu.Lock()
	defer mu.Unlock()
	if len(said) != 2 || said[0] != "Yuna|one" || said[1] != "Yuna|two" {
		t.Errorf("synthesized %v, want one then two in the chosen voice", said)
	}
	if want := 2 * 50 * Rate / 1000 * 2; len(got) != want {
		t.Errorf("emitted %d bytes, want %d", len(got), want)
	}
}

// Falling behind must cost the oldest line, not the newest. A listener wants
// what is being said now; playRing decides the same way for the same reason.
func TestABacklogDropsTheOldestLine(t *testing.T) {
	var mu sync.Mutex
	var said []string
	release := make(chan struct{})
	s := newSpeakerWith("V", func([]byte) {}, func(ctx context.Context, voice, text string) ([]byte, error) {
		mu.Lock()
		said = append(said, text)
		mu.Unlock()
		<-release // hold the worker inside the first utterance
		return nil, nil
	})
	defer func() { close(release); s.Stop() }()

	s.Say("first")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(said) == 1 }, "the worker to start")

	for _, line := range []string{"a", "b", "c", "d", "e"} {
		s.Say(line)
	}
	if _, dropped, _ := s.Stats(); dropped != 2 {
		t.Errorf("dropped %d lines, want 2 (queue holds %d)", dropped, queueDepth)
	}
	s.mu.Lock()
	queued := append([]string(nil), s.queue...)
	s.mu.Unlock()
	if len(queued) != queueDepth || queued[0] != "c" || queued[queueDepth-1] != "e" {
		t.Errorf("queue holds %v, want the newest %d lines", queued, queueDepth)
	}
}

// A voice uninstalled after it was chosen, or any other synthesis failure,
// must not take the captions down. Captions are the product.
func TestSynthesisFailureIsNotFatal(t *testing.T) {
	var mu sync.Mutex
	var said []string
	s := newSpeakerWith("Gone", func([]byte) {}, fakeSynth(10, &said, &mu, errors.New("no such voice")))
	defer s.Stop()

	s.Say("hello")
	waitFor(t, func() bool {
		_, _, failed := s.Stats()
		return failed == 1
	}, "the failure to be counted")

	// And the speaker is still alive to try the next line.
	s.Say("again")
	waitFor(t, func() bool {
		_, _, failed := s.Stats()
		return failed == 2
	}, "the speaker to keep going after a failure")
}

func TestSetVoiceAppliesToTheNextLine(t *testing.T) {
	var mu sync.Mutex
	var said []string
	s := newSpeakerWith("Old", func([]byte) {}, fakeSynth(10, &said, &mu, nil))
	defer s.Stop()

	s.Say("one")
	waitFor(t, func() bool {
		spoken, _, _ := s.Stats()
		return spoken == 1
	}, "the first line")
	s.SetVoice("New")
	s.Say("two")
	waitFor(t, func() bool {
		spoken, _, _ := s.Stats()
		return spoken == 2
	}, "the second line")

	mu.Lock()
	defer mu.Unlock()
	if said[0] != "Old|one" || said[1] != "New|two" {
		t.Errorf("synthesized %v, want the voice to change on the second line", said)
	}
}

func TestStopIsIdempotentAndSilencesTheQueue(t *testing.T) {
	var mu sync.Mutex
	var said []string
	s := newSpeakerWith("V", func([]byte) {}, fakeSynth(10, &said, &mu, nil))
	s.Stop()
	s.Stop() // must not panic or block
	s.Say("after stop")
	time.Sleep(20 * time.Millisecond)
	if spoken, _, _ := s.Stats(); spoken != 0 {
		t.Errorf("spoke %d lines after Stop", spoken)
	}
}

// The player's ring holds PlayRingMS; handing it a whole utterance at once
// would overflow it and drop most of the words. The speaker must never run
// more than leadMS ahead of realtime.
func TestTheSpeakerPacesItselfToTheRing(t *testing.T) {
	var mu sync.Mutex
	var said []string
	type mark struct {
		at    time.Duration
		bytes int
	}
	start := time.Now()
	var marks []mark
	total := 0
	s := newSpeakerWith("V", func(b []byte) {
		mu.Lock()
		total += len(b)
		marks = append(marks, mark{time.Since(start), total})
		mu.Unlock()
	}, fakeSynth(3000, &said, &mu, nil)) // three seconds of audio at once
	defer s.Stop()

	s.Say("a long sentence")
	waitFor(t, func() bool {
		spoken, _, _ := s.Stats()
		return spoken == 1
	}, "the utterance to finish")

	mu.Lock()
	defer mu.Unlock()
	worst := time.Duration(0)
	for _, m := range marks {
		played := time.Duration(m.bytes) * time.Second / time.Duration(Rate*2)
		if ahead := played - m.at; ahead > worst {
			worst = ahead
		}
	}
	t.Logf("peak lead over realtime: %v (limit %dms)", worst.Round(time.Millisecond), leadMS)
	if worst > (leadMS+250)*time.Millisecond {
		t.Errorf("ran %v ahead of realtime — the player's ring is %d ms and would drop audio",
			worst, 2000)
	}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The one test that touches the real synthesizer, skipped where it is absent.
func TestTheRealSynthesizerProducesTheRateThePlayerExpects(t *testing.T) {
	if !Available() {
		t.Skip("no `say` on this machine")
	}
	voices, err := Voices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(voices) == 0 {
		t.Skip("no voices installed")
	}
	var voice string
	for _, v := range voices {
		if v.Matches("en") {
			voice = v.Name
			break
		}
	}
	if voice == "" {
		t.Skip("no English voice installed")
	}
	pcm, err := Synthesize(context.Background(), voice, "The quick brown fox.")
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm) < Rate/2 {
		t.Errorf("%q produced %d bytes — under a quarter second of audio", voice, len(pcm))
	}
	if len(pcm)%2 != 0 {
		t.Error("odd byte count — that is not PCM16")
	}
	if strings.Contains(voice, "|") {
		t.Skip()
	}
}

// Clear drops what is queued but not yet spoken. A session that has stopped
// must not keep talking: the captions are already gone from the screen, so a
// sentence arriving afterwards has nothing on screen to belong to.
func TestClearDropsWhatHasNotBeenSpoken(t *testing.T) {
	var mu sync.Mutex
	var said []string
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }

	s := newSpeakerWith("V", func([]byte) {}, func(_ context.Context, _, text string) ([]byte, error) {
		mu.Lock()
		said = append(said, text)
		mu.Unlock()
		<-release // hold the worker inside the first utterance
		return make([]byte, 10*Rate/1000*2), nil
	})
	defer func() { letGo(); s.Stop() }()

	s.Say("first")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(said) == 1 }, "the worker to start")
	s.Say("second")
	s.Say("third")

	s.Clear()
	s.mu.Lock()
	queued := len(s.queue)
	s.mu.Unlock()
	if queued != 0 {
		t.Fatalf("%d lines still queued after Clear", queued)
	}

	// The one already in flight is abandoned too — Clear is how the
	// translation is muted, and finishing that line would be seconds of
	// speech after the mute — and nothing behind it is spoken.
	letGo()
	time.Sleep(50 * time.Millisecond)
	if spoken, _, _ := s.Stats(); spoken != 0 {
		t.Errorf("%d lines spoken after Clear, want none", spoken)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(said) != 1 || said[0] != "first" {
		t.Errorf("synthesized %v, want only the line already in flight", said)
	}
}

// A line part-way out when Clear comes stops at once: not one more block.
func TestClearStopsTheLineBeingSpoken(t *testing.T) {
	var mu sync.Mutex
	var said []string
	blocks := 0
	cleared := false
	after := 0
	var s *Speaker
	s = newSpeakerWith("V", func([]byte) {
		mu.Lock()
		defer mu.Unlock()
		blocks++
		if cleared {
			after++
		}
	}, fakeSynth(3000, &said, &mu, nil)) // 3 s: paced, so it is still going
	defer s.Stop()
	s.Say("a long sentence")
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return blocks >= 3 }, "speech to start")
	mu.Lock()
	cleared = true
	mu.Unlock()
	s.Clear()
	time.Sleep(1500 * time.Millisecond) // well past where pacing would resume
	mu.Lock()
	defer mu.Unlock()
	if after > 1 { // one block may already be past the check
		t.Errorf("%d blocks sent after Clear", after)
	}
}

// Clear is not Stop: the speaker keeps working, because a session can stop and
// start again without rebuilding it.
func TestClearLeavesTheSpeakerUsable(t *testing.T) {
	var mu sync.Mutex
	var said []string
	s := newSpeakerWith("V", func([]byte) {}, fakeSynth(5, &said, &mu, nil))
	defer s.Stop()

	s.Clear()
	s.Say("after")
	waitFor(t, func() bool { spoken, _, _ := s.Stats(); return spoken == 1 }, "a line after Clear")

	mu.Lock()
	defer mu.Unlock()
	if len(said) != 1 || said[0] != "V|after" {
		t.Errorf("synthesized %v after Clear, want the new line", said)
	}
}

// Voice reports what the next line will use — the Preferences dialog reads it
// back to show which entry is selected.
func TestVoiceReportsWhatWasSet(t *testing.T) {
	s := newSpeakerWith("Yuna", func([]byte) {}, fakeSynth(1, nil, nil, nil))
	defer s.Stop()

	if got := s.Voice(); got != "Yuna" {
		t.Errorf("Voice() = %q, want the one it was built with", got)
	}
	s.SetVoice("Samantha")
	if got := s.Voice(); got != "Samantha" {
		t.Errorf("Voice() = %q after SetVoice", got)
	}
	s.SetVoice("")
	if got := s.Voice(); got != "" {
		t.Errorf("Voice() = %q, want the model's voice back", got)
	}
}

// Failing counts failures in a row, so the window can tell a voice that is
// not working from one line the synthesizer choked on.
func TestFailuresInARowAreCountedAndASuccessEndsThem(t *testing.T) {
	var mu sync.Mutex
	broken := true
	synth := func(_ context.Context, _, _ string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if broken {
			return nil, errors.New("no such voice")
		}
		return make([]byte, 2*Rate/100), nil
	}
	s := newSpeakerWith("Gone", func([]byte) {}, synth)
	defer s.Stop()

	for i := 1; i <= 3; i++ {
		s.Say("line")
		waitFor(t, func() bool { return s.Failing() == i }, "the failure to be counted in the streak")
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	s.Say("this one works")
	waitFor(t, func() bool { return s.Failing() == 0 }, "a success to end the streak")
}

// A synthesizer that never answers — a hung PowerShell — is given up on and
// counted as a failure, so the next line gets its turn and the window can see
// the voice is not working. Before, it held the worker for the session.
func TestAHungSynthesizerIsGivenUpOn(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	synth := func(ctx context.Context, _, _ string) ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := newSpeakerTimed("Stuck", func([]byte) {}, synth, 50*time.Millisecond)
	defer s.Stop()

	s.Say("first")
	waitFor(t, func() bool { return s.Failing() == 1 }, "the hung line to time out")
	s.Say("second")
	waitFor(t, func() bool { return s.Failing() == 2 }, "the next line to be tried")
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Errorf("synthesizer called %d times, want 2", calls)
	}
}

// A synthesizer slower than the player's lead — PowerShell starting for every
// line on Windows — used to leave a gap at every line boundary, because the
// next line was only synthesized once this one had been handed over. Now it
// is synthesized while this one plays: a second to synthesize lines of 1.2 s
// leaves no gap. Before 1.17 this measured two late lines out of three.
func TestTheNextLineIsReadyBeforeThisOneEnds(t *testing.T) {
	var mu sync.Mutex
	var said []string
	slow := fakeSynth(1200, &said, &mu, nil)
	s := newSpeakerWith("V", func([]byte) {}, func(ctx context.Context, voice, text string) ([]byte, error) {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return slow(ctx, voice, text)
	})
	defer s.Stop()

	for _, line := range []string{"one", "two", "three"} {
		s.Say(line)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if spoken, _, _ := s.Stats(); spoken == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("three lines were not spoken")
		}
		time.Sleep(10 * time.Millisecond)
	}
	avg, worst, late, gap := s.Timing()
	t.Logf("synthesis avg %v max %v; late %d (%v)", avg.Round(time.Millisecond), worst.Round(time.Millisecond), late, gap)
	if late != 0 {
		t.Errorf("%d lines were not ready when the one before ended (%v of silence)", late, gap)
	}
	if avg < 900*time.Millisecond || worst < avg {
		t.Errorf("synthesis timed at avg %v max %v, want about a second", avg, worst)
	}
}

// A synthesizer slower than the lines themselves cannot be hidden, and the
// silence it leaves is counted — it is what the log needs to tell a slow
// voice from a slow network.
func TestALateLineIsCounted(t *testing.T) {
	var mu sync.Mutex
	var said []string
	short := fakeSynth(300, &said, &mu, nil)
	s := newSpeakerWith("V", func([]byte) {}, func(ctx context.Context, voice, text string) ([]byte, error) {
		time.Sleep(time.Second)
		return short(ctx, voice, text)
	})
	defer s.Stop()
	s.Say("one")
	s.Say("two")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if spoken, _, _ := s.Stats(); spoken == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("two lines were not spoken")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _, late, gap := s.Timing()
	if late != 1 || gap < 500*time.Millisecond || gap > 900*time.Millisecond {
		t.Errorf("late %d with %v of silence, want 1 and about 0.7 s", late, gap)
	}
}

// A Clear flushes what was sent, so the first line after one follows nothing
// and is never late — however long it takes, and whatever the cleared line
// would still have been playing.
func TestALineAfterAClearIsNotLate(t *testing.T) {
	var mu sync.Mutex
	var said []string
	short := fakeSynth(300, &said, &mu, nil)
	s := newSpeakerWith("V", func([]byte) {}, func(ctx context.Context, voice, text string) ([]byte, error) {
		time.Sleep(time.Second)
		return short(ctx, voice, text)
	})
	defer s.Stop()
	s.Say("one")
	waitSpoken := func(n int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if spoken, _, _ := s.Stats(); spoken == n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d lines were not spoken", n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitSpoken(1)
	s.Clear()
	s.Say("two")
	waitSpoken(2)
	if _, _, late, gap := s.Timing(); late != 0 {
		t.Errorf("the first line after a Clear counted late, with %v of silence", gap)
	}
}
