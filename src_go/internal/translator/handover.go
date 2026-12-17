package translator

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Warm handover: the replacement is opened the moment the warning arrives and
// fed the same audio as the session it replaces, unheard, until both have
// fallen quiet at the same time. Then the replacement is heard from and the
// old session closed in one step.
//
// What it replaces is a cold swap. There the replacement started listening at
// the swap and needed 3.3–5.2 s of input before it said anything, which the
// retiring session's tail covered with about 2 s of silence left over at every
// handover. The replacement's first audio is also where the far end's
// frozen-and-fading buzz lives (8 of 15 measured), and the retiring session,
// starved of input mid-sentence, ended its last word on another (5 of 10
// handovers). A warm replacement has done its warm-up and its opening before
// anyone hears it, and the old session is only cut off once it has finished
// what it was saying.
//
// These are variables so the tests can shorten them. Nothing outside a test
// changes them.
var (
	// HandoverQuiet is how long both sessions' output must have been silent,
	// with both their latest captions closing a sentence, for the switch.
	// Measured on Gemini (spike o3_handover, the Korean fixture): output
	// pauses are short, and two sessions translating the same speech rarely
	// pause together — 0.5 s of shared silence never came in 45 s of
	// warm-up, and the switch was forced. 200 ms of silence in the audio
	// itself, at a sentence end in both, came for 1.0–1.2 s in every
	// handover.
	HandoverQuiet = 200 * time.Millisecond

	// HandoverMatch is how alike the two sessions' last sentences must be.
	// A shared pause is not enough on its own: a fresh OpenAI session runs
	// ahead of the one it replaces (measured, spike o3_handover), so both
	// fell quiet at sentence ends a whole sentence apart, and the switch lost
	// "There are no sentence breaks." Two translations of the same source
	// sentence scored a median 0.81 and a 10th percentile 0.65 on character
	// bigrams; unrelated sentences a median 0.16 and a 90th percentile 0.31.
	HandoverMatch = 0.5

	// HandoverWarm is how long the replacement must have been producing audio
	// before it may be switched to: past its opening, where the latest
	// measured freeze ended 0.84 s in, with margin.
	HandoverWarm = 1500 * time.Millisecond

	// HandoverGateQuiet is how long both sessions must have been silent for a
	// switch under the music gate — and the old one at a sentence end. Far longer
	// than HandoverQuiet on purpose: blobs arrive every ~250 ms (Gemini) or
	// ~210 ms (OpenAI), so 200 ms of silence passes between almost any two
	// blobs of continuous speech, and the gate path, which asks for no matching
	// sentence, switched mid-sentence at the real arrival rate (the red team's
	// fourth round, 3 of 3). The longest measured gap between Gemini blobs in
	// speech is 0.39 s; a second clears it, and a song lasts minutes.
	HandoverGateQuiet = time.Second

	// HandoverMaxWait caps the wait however much grace there is. Gemini
	// warns 50 s ahead, but OpenAI's session warns itself ten minutes ahead,
	// and waiting most of that for a pause would be ten minutes of two
	// billed sessions. Measured waits for a pause: 6.5–23.8 s.
	HandoverMaxWait = 45 * time.Second

	// HandoverReserve is the part of the server's grace the wait never
	// spends. The replacement is already open and warm, so the switch itself
	// is instant; this only keeps it clear of the far end hanging up.
	HandoverReserve = 5 * time.Second

	// ProactiveHandoverAfter is when, on Gemini, a session's warm handover
	// starts without waiting for go_away: five minutes before
	// GeminiSessionLimit. Waiting for the warning left the handover at most
	// 45 s to find a shared pause — measured waits ran to 23.8 s, and a wait
	// that ran out switched mid-sentence. Until 1.19.0 the model ended a
	// session about nine minutes in and this was eight.
	ProactiveHandoverAfter = 55 * time.Minute

	// ProactiveMaxWait caps an early handover's wait for a pause. The wait
	// also never runs past GeminiSessionLimit − ProactiveSwitchMargin of the
	// session's age, which is the binding limit when the replacement was
	// slow to open; a warning that states its grace sets an earlier deadline
	// when it ends sooner. Two sessions are billed for the length of the
	// wait; measured waits for a pause were 6.5–23.8 s.
	ProactiveMaxWait = 4*time.Minute + 30*time.Second

	// ProactiveMinWait is the least an early wait is worth starting with.
	// A replacement needs its warm-up (3.3–5.2 s measured on the 3.5 model)
	// and HandoverWarm before a pause can be judged; with less left than
	// this the early replacement is dropped rather than forced in cold.
	ProactiveMinWait = 10 * time.Second

	// ProactiveSwitchMargin is how far before GeminiSessionLimit an early
	// handover's wait ends, pause or not.
	ProactiveSwitchMargin = 30 * time.Second

	// ProactiveRetry is how long after a failed early handover — a
	// replacement that would not open or died warming — the next one starts.
	// Until 1.19.0 a failure waited for the server's warning, which the 3.5
	// model sent a minute later; Gemini 4's is not known to come at all.
	ProactiveRetry = 30 * time.Second

	// GeminiSessionLimit is how long Google states a gemini-4-live-translate
	// session lasts. ProactiveHandoverAfter and the waits above are placed
	// against it; the server's go_away, if it comes sooner, still wins.
	GeminiSessionLimit = 60 * time.Minute

	// GeminiSelfWarning is how far before GeminiSessionLimit a Gemini
	// session that the server has not warned warns itself, warm handover on
	// or off — OpenAI's rule, for the same reason: the limit may arrive with
	// no warning. The swap then takes the warned path (retirement, adaptive
	// prep, a last warm handover) instead of the session being cut.
	GeminiSelfWarning = time.Minute

	// handoverPoll is how often the supervisor looks for the moment. A pause
	// lasts a second or two, so this has to be fine-grained, unlike prepPoll.
	handoverPoll = 20 * time.Millisecond
)

// voiceRMS is the level above which a blob of translated audio counts as
// speech. Both models send digital zeros between utterances; -50 dBFS is far
// above that and far below any word.
const voiceRMS = 0.003

// handOver opens a warm replacement for old and waits for the moment to
// switch to it. It returns the replacement, ready to be made active, or nil:
// no stated grace, a replacement that would not open or died warming, or the
// run stopping. After go_away, nil means a cold swap. Early, it means the
// supervisor keeps the old session and waits for the warning.
//
// It runs either after go_away or, on Gemini, early — ProactiveHandoverAfter
// into the session, with no warning yet. An early wait has no deadline of its
// own beyond ProactiveMaxWait; when a warning that states its grace arrives
// during it, the warning's budget becomes the deadline if it is sooner. A
// warning that states none leaves the early cap in place.
//
// It chooses only *when*: whatever happens, the switch is made before the
// server's deadline.
func (t *Translator) handOver(ctx context.Context, old *sessionHolder) *sessionHolder {
	early := !old.sawGoAway()
	if !early && handoverBudget(old.graceLeft()) <= 0 {
		return nil
	}
	next := t.openSession(ctx, true)
	if next == nil {
		return nil
	}
	t.mu.Lock()
	t.warming = next
	t.mu.Unlock()
	// Taken now, not before the open: connecting can take up to
	// OpenTimeout, and that time comes out of the server's grace too.
	budget := earlyBudget(old.age())
	switch {
	case !early:
		budget = max(handoverBudget(old.graceLeft()), 0)
	case old.graceStated():
		// Warned while the early replacement was opening. With grace to
		// spend the warning's budget applies, as below. With none left the
		// replacement has heard nothing, and switching to it now would cut
		// the old session off for 3–5 s of a cold start's silence — worse
		// than a cold swap, which holds the old session back to cover it
		// (the red team's first finding on this path).
		if b := handoverBudget(old.graceLeft()); b > 0 {
			budget = b
		} else {
			slog.Info("warned with no grace left while the early replacement opened — swapping cold")
			t.dropWarming(next)
			return nil
		}
	}
	// Only for an early wait nobody has warned about (an unwarned session is
	// always an early one). Once the server has stated its grace the budget
	// is the server's, the replacement is the best there will be, and
	// dropping it only opened another, colder one (the red team's third
	// round).
	if !old.graceStated() && budget < min(ProactiveMinWait, ProactiveMaxWait) {
		// Opening took nearly all of what was left before the limit. A
		// forced switch to a replacement that has heard nothing would cut
		// the old session off mid-sentence and leave the replacement's
		// warm-up as silence; the self-warning's swap — a last warm try,
		// else a cold swap that retires the old session to cover the
		// start — is the better ending.
		slog.Info("the early replacement opened too close to the session limit — dropping it",
			"budget", budget.Round(time.Second))
		t.dropWarming(next)
		return nil
	}
	slog.Info("warming a replacement session", "budget", budget.Round(time.Second), "early", early)

	// switchTo hands the replacement over, unless it died in the meantime:
	// a select with several ready cases picks one at random, so the pause
	// test can win against the replacement closing. Switching to a dead
	// session would close the healthy old one for nothing.
	started := time.Now()
	switchTo := func(quiet bool) *sessionHolder { return t.claim(next, quiet, time.Since(started)) }

	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	deadlineAt := time.Now().Add(budget)
	// warned fires when go_away arrives during an early wait; nil otherwise.
	var warned <-chan struct{}
	if early {
		warned = old.goAway
	}
	ticker := time.NewTicker(handoverPoll)
	defer ticker.Stop()
	polls := 0
	for {
		select {
		case <-ctx.Done():
			t.dropWarming(next)
			return nil
		case <-next.closed:
			slog.Warn("the warming replacement ended before the switch — swapping cold")
			t.dropWarming(next)
			return nil
		case <-old.closed:
			slog.Info("the session ended while its replacement warmed — switching now",
				"warm", next.warmFor() > 0)
			return switchTo(false)
		case <-warned:
			warned = nil
			// The server has now said how long is left. Its budget wins if
			// it ends sooner; a warning with no stated grace leaves the
			// early cap in place.
			if old.graceStated() {
				if b := max(handoverBudget(old.graceLeft()), 0); time.Until(deadlineAt) > b {
					deadline.Reset(b)
					deadlineAt = time.Now().Add(b)
				}
			}
			slog.Info("the server warned during an early handover",
				"time_left", time.Until(deadlineAt).Round(time.Second))
		case <-deadline.C:
			slog.Info("no pause came — switching anyway",
				"waited", time.Since(started).Round(time.Millisecond))
			return switchTo(false)
		case <-ticker.C:
			// What the decision below sees, for tuning its thresholds from a
			// real run rather than by guessing. Debug only, and thinned to
			// ten a second.
			if polls++; polls%5 == 0 && slog.Default().Enabled(ctx, slog.LevelDebug) {
				slog.Debug("handover poll",
					"old_quiet_ms", old.quietFor().Milliseconds(),
					"new_quiet_ms", next.quietFor().Milliseconds(),
					"new_warm_ms", next.warmFor().Milliseconds(),
					"old_end", old.sentenceEnded.Load(),
					"new_end", next.sentenceEnded.Load(),
					"match", similarity(lastSentence(old.recentText()), lastSentence(next.recentText())))
			}
			// A song is better than a pause: nobody is listening at all. But
			// the gate withholds input, not output — the old session is still
			// translating what was said just before the song, and switching
			// then muted it mid-sentence (the red team's third round). So the
			// gate also waits for both to fall quiet, which with no input
			// going out they do within seconds; the replacement need not be
			// warm, since nothing is being said for it to warm up on.
			if t.adaptivePrep && t.quietMoment != nil && t.quietMoment() && gateQuiet(old, next) {
				slog.Info("switching sessions under the music gate",
					"waited", time.Since(started).Round(time.Millisecond))
				t.notePreppedSwap(time.Since(started))
				return switchTo(true)
			}
			if next.warmFor() >= HandoverWarm && pauseShared(old, next) {
				slog.Info("switching sessions in a pause",
					"waited", time.Since(started).Round(time.Millisecond))
				return switchTo(true)
			}
		}
	}
}

// claim hands the replacement over for the switch, unless it has closed in
// the meantime — see switchTo in handOver — in which case it is dropped and
// the swap falls back to a cold one.
func (t *Translator) claim(next *sessionHolder, quiet bool, waited time.Duration) *sessionHolder {
	if next.isClosed() {
		slog.Warn("the warming replacement ended at the switch — swapping cold")
		t.dropWarming(next)
		return nil
	}
	t.noteHandover(quiet, waited)
	return next
}

// earlyBudget is how long an early handover may wait for a pause, given the
// old session's age once the replacement has opened.
func earlyBudget(age time.Duration) time.Duration {
	return max(min(ProactiveMaxWait, GeminiSessionLimit-ProactiveSwitchMargin-age), 0)
}

// handoverBudget is how long a warm handover may wait for a pause, given the
// grace the server stated.
func handoverBudget(grace time.Duration) time.Duration {
	return min(grace-HandoverReserve, HandoverMaxWait)
}

// dropWarming closes a replacement that will not be switched to.
func (t *Translator) dropWarming(next *sessionHolder) {
	t.mu.Lock()
	if t.warming == next {
		t.warming = nil
	}
	t.mu.Unlock()
	t.closeSession(next)
}

// noteHandover records whether a warm switch found its moment, and how long
// it waited.
func (t *Translator) noteHandover(quiet bool, waited time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if quiet {
		t.stats.QuietHandovers++
	} else {
		t.stats.ForcedHandovers++
	}
	t.stats.HandoverWaitsMS = append(t.stats.HandoverWaitsMS, float64(waited.Microseconds())/1000.0)
}

// noteOutput records what one message says about whether this session is
// speaking. Called by the session's own receive loop for every message.
func (h *sessionHolder) noteOutput(msg Message) {
	now := time.Now().UnixNano()
	if len(msg.Audio) > 0 {
		h.firstAudio.CompareAndSwap(0, now)
		// The blob arrives as it ends, so the voice in it stopped as long
		// before now as the silence at its tail lasts. Measuring by arrival
		// alone could not see a pause shorter than the ~250 ms between blobs.
		if tail, voiced := trailingSilence(msg.Audio); voiced {
			h.lastVoice.Store(now - tail.Nanoseconds())
		}
	}
	if msg.TargetText != "" {
		h.lastVoice.Store(now)
		// A fragment of nothing but space says nothing about where the
		// sentence is; it must not undo the sentence end before it.
		if strings.TrimSpace(msg.TargetText) != "" {
			h.sentenceEnded.Store(endsSentence(msg.TargetText))
		}
		h.noteText(msg.TargetText)
		if h.warming.Load() && slog.Default().Enabled(context.Background(), slog.LevelDebug) {
			slog.Debug("warming caption", "text", msg.TargetText)
		}
	}
}

// endsSentence reports whether a caption fragment closes a sentence.
func endsSentence(text string) bool {
	t := strings.TrimRight(text, " \t\n\"'”’)")
	if t == "" {
		return false
	}
	switch t[len(t)-1] {
	case '.', '?', '!':
		return true
	}
	return strings.HasSuffix(t, "。") || strings.HasSuffix(t, "？") || strings.HasSuffix(t, "！")
}

// quietFor is how long this session has said nothing. A session that has
// never spoken has been quiet since it opened.
func (h *sessionHolder) quietFor() time.Duration {
	last := h.lastVoice.Load()
	if last == 0 {
		last = h.openedAt.Load()
	}
	if last == 0 {
		return 0
	}
	return time.Duration(time.Now().UnixNano() - last)
}

// warmFor is how long this session has been producing audio; zero until its
// first blob.
func (h *sessionHolder) warmFor() time.Duration {
	first := h.firstAudio.Load()
	if first == 0 {
		return 0
	}
	return time.Duration(time.Now().UnixNano() - first)
}

// trailingSilence measures the silence at the end of a blob of 24 kHz PCM16,
// in 10 ms windows, and reports whether there was any voice before it.
func trailingSilence(pcm []byte) (time.Duration, bool) {
	const window = 240 * 2 // 10 ms at 24 kHz, in bytes
	n := len(pcm) / window
	for i := n - 1; i >= 0; i-- {
		if rms(pcm[i*window:(i+1)*window]) >= voiceRMS {
			return time.Duration(n-1-i) * 10 * time.Millisecond, true
		}
	}
	return 0, false
}

// pauseShared reports whether both sessions are in the same pause: silent
// for HandoverQuiet, both at a sentence end, and that sentence the same one.
//
// A looser test was tried for late in the wait — longer silence, no sentence
// end asked — and it lost a clause, "This figure is a bit higher than
// expected", that the replacement had already said unheard. Nothing loose is
// safe while the two can be at different places in the speech, so the only
// fallback is the deadline.
func pauseShared(old, next *sessionHolder) bool {
	if old.quietFor() < HandoverQuiet || next.quietFor() < HandoverQuiet ||
		!old.sentenceEnded.Load() || !next.sentenceEnded.Load() {
		return false
	}
	a, b := lastSentence(old.recentText()), lastSentence(next.recentText())
	return digits(a) == digits(b) && similarity(a, b) >= HandoverMatch
}

// digits is every digit in s, in order. Two sentences built the same way —
// "Sales rose 5% in the first quarter", "… 7% in the second" — score well
// above HandoverMatch on their shared words, and the numbers are what tell
// them apart. A translation keeps a number as a number, so two sessions
// translating one sentence agree on its digits.
func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// recentTextBytes is how much of a session's captions noteText keeps: a few
// sentences, enough to find the last one.
const recentTextBytes = 600

// noteText keeps the tail of this session's captions.
func (h *sessionHolder) noteText(text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recent += text
	if over := len(h.recent) - recentTextBytes; over > 0 {
		cut := over
		for cut < len(h.recent) && !utf8.RuneStart(h.recent[cut]) {
			cut++
		}
		h.recent = h.recent[cut:]
	}
}

func (h *sessionHolder) recentText() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.recent
}

// lastSentence is the final complete sentence of text, without the text
// before it.
//
// A full stop between two digits is a decimal point, not a sentence end:
// cutting " The average delay was 3.3 seconds." at it left "3 seconds", and
// two different numeric sentences shrank to tails that matched (the red
// team's second round).
func lastSentence(text string) string {
	t := strings.TrimRight(text, " \t\n\"'”’)")
	t = strings.TrimRightFunc(t, isTerminator)
	for i := len(t); i > 0; {
		r, size := utf8.DecodeLastRuneInString(t[:i])
		i -= size
		if isTerminator(r) && !decimalPoint(t, i, size) {
			return strings.TrimSpace(t[i+size:])
		}
	}
	return strings.TrimSpace(t)
}

// decimalPoint reports whether the terminator at t[i:i+size] is a full stop
// with a digit on each side.
func decimalPoint(t string, i, size int) bool {
	if t[i] != '.' || i == 0 || i+size >= len(t) {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(t[:i])
	after, _ := utf8.DecodeRuneInString(t[i+size:])
	return unicode.IsDigit(before) && unicode.IsDigit(after)
}

func isTerminator(r rune) bool {
	switch r {
	case '.', '?', '!', '。', '？', '！':
		return true
	}
	return false
}

// similarity is the Dice coefficient of two strings' character bigrams,
// letters, digits and marks only, case folded. Language-agnostic: it works on
// Korean syllables as it does on English letters, and it forgives the
// different wording two sessions give the same sentence.
func similarity(a, b string) float64 {
	ga, gb := bigrams(a), bigrams(b)
	total := 0
	for _, n := range ga {
		total += n
	}
	for _, n := range gb {
		total += n
	}
	if total == 0 {
		return 0
	}
	shared := 0
	for g, n := range ga {
		shared += min(n, gb[g])
	}
	return 2 * float64(shared) / float64(total)
}

// bigrams counts the character pairs of s: letters, digits and combining
// marks, case-folded and NFC-composed. Marks count because a Gujarati vowel
// sign is one (Mn/Mc), and dropping it threw away the part of each syllable
// that tells two sentences apart. NFC because one session may send "más"
// composed and another decomposed. Korean and English carry no marks once
// composed, so neither changes.
func bigrams(s string) map[[2]rune]int {
	var rs []rune
	for _, r := range strings.ToLower(norm.NFC.String(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			rs = append(rs, r)
		}
	}
	out := map[[2]rune]int{}
	for i := 0; i+1 < len(rs); i++ {
		out[[2]rune{rs[i], rs[i+1]}]++
	}
	return out
}

// gateQuiet reports whether a switch under the music gate is safe: the old
// session has finished a sentence and both have been silent for
// HandoverGateQuiet. The replacement need not be warm — nothing is being said
// for it to warm up on — nor at a sentence end, since if it has said
// anything, it has been silent long enough to have finished it.
func gateQuiet(old, next *sessionHolder) bool {
	return old.sentenceEnded.Load() &&
		old.quietFor() >= HandoverGateQuiet && next.quietFor() >= HandoverGateQuiet
}
