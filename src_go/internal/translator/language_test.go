package translator

import (
	"testing"

	"golang.org/x/text/unicode/norm"
)

// Real caption pairs from two Gemini sessions translating the same Korean
// fixture into Gujarati (spikes/l2_languages, 2026-12-13; RESULTS.md). The
// near-hit is the closest same-source pair to the threshold with matching
// digits, the near-miss the closest unrelated one. Counting vowel signs moved
// same-source pairs up or left them (0.63→0.66 here, 0.42→0.53 for the 14%/16%
// pair below) and kept unrelated ones at or under 0.34; the bigram check at
// the end pins that the signs are counted at all.
func TestGujaratiSentencesMatchAcrossSessions(t *testing.T) {
	sameA := "ખર્ચની બાબતમાં, માનવ સંસાધન ખર્ચ અપેક્ષા કરતાં થોડો વધુ વધ્યો છે."
	sameB := "ખર્ચની દ્રષ્ટિએ, કર્મચારી ખર્ચ અપેક્ષા કરતાં થોડો વધુ વધ્યો છે."
	if got := similarity(sameA, sameB); got < HandoverMatch || got > 0.75 {
		t.Errorf("same-source pair scores %.2f; measured 0.66, must be ≥ %.2f", got, HandoverMatch)
	}
	unrelatedA := "પહેલા ત્રીજા ક્વાર્ટરના વેચાણથી શરૂઆત કરીએ."
	unrelatedB := "આગળ, ચોથા ક્વાર્ટરના અંદાજ છે."
	if got := similarity(unrelatedA, unrelatedB); got >= HandoverMatch || got < 0.25 {
		t.Errorf("unrelated pair scores %.2f; measured 0.34, must be < %.2f", got, HandoverMatch)
	}
	withMarks := similarity(
		"એકંદરે, કુલ વેચાણ ગયા વર્ષના સમાન સમયગાળા કરતાં 14% વધ્યું છે.",
		"એકંદરે, કુલ વેચાણ ગયા વર્ષના સમાન સમયગાળા કરતાં 14% વધ્યું છે.")
	if withMarks != 1 {
		t.Errorf("identical sentence scores %.2f", withMarks)
	}
	if got := len(bigrams("છે")); got != 1 {
		t.Errorf("છે yields %d bigrams; its vowel sign is a mark and must count", got)
	}
}

// One session translated "14%" as "16%". The words match well enough (0.53);
// the digits are what keep the switch from treating them as one sentence.
func TestTheDigitGuardHoldsInGujarati(t *testing.T) {
	a := "એકંદરે, કુલ વેચાણ ગયા વર્ષના સમાન સમયગાળા કરતાં 14% વધ્યું છે."
	b := "એકંદરે વેચાણ ગયા ક્વાર્ટરની સરખામણીમાં 16% વધ્યું છે."
	if similarity(a, b) < HandoverMatch {
		t.Fatalf("expected the words alone to pass (measured 0.53), got %.2f", similarity(a, b))
	}
	if digits(a) == digits(b) {
		t.Error("the digit guard did not tell 14% from 16%")
	}
}

// One session may send "más" composed and another decomposed.
func TestComposedAndDecomposedSpanishMatch(t *testing.T) {
	composed := "El margen fue más alto de lo esperado."
	decomposed := norm.NFD.String(composed)
	if composed == decomposed {
		t.Fatal("NFD did not decompose the fixture")
	}
	if got := similarity(composed, decomposed); got != 1 {
		t.Errorf("composed vs decomposed scores %.2f, want 1", got)
	}
}
