package captions

import "testing"

// Sentence ends in the languages added in 1.18.0, and the old Korean defect
// the same rule fixed. Near-misses sit beside each near-hit: the initial "J."
// and the title "Sra." must keep not ending a sentence.
func TestSentenceEndsAcrossLanguages(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		// Gujarati: the vowel sign of છે is a mark, not a letter. Stripping it
		// left one letter, read as an initial.
		{"સમગ્ર વેચાણ 14% વધ્યું છે.", true},
		{"ગયા વર્ષે આ સારું હતું.", true},
		{"આ છ.", true}, // a lone consonant is not an initial in a caseless script
		// Korean: a one-syllable last word is a word.
		{"그렇게 해.", true},
		{"이제 돼.", true},
		{"끝났습니다.", true},
		// Spanish.
		{"¿Cómo estás?", true},
		{"¡Qué bien!", true},
		{"Las ventas aumentaron un 14%.", true},
		{"Hablamos con la Sra.", false},
		{"Saludos a la Srta.", false},
		{"Llegamos a las 3 p.", false}, // "p. m." continues
		{"Son las 3 p. m.", true},      // and ends there
		{"Abrimos a las 9 a. m.", true},
		{"Lo firmó J. M.", false}, // still initials
		{"Gracias a Ud.", true},   // not on the list: it ends sentences
		// English, unchanged.
		{"Signed, J.", false},
		{"(Dr.", false},
		{"Yes, I agree.", true},
		{"Plan B.", false},
		// A decomposed initial is still an initial, like the composed one.
		{"Firmado, \u00c9.", false},
		{"Firmado, E\u0301.", false},
	}
	for _, c := range cases {
		if got := looksFinished(c.line); got != c.want {
			t.Errorf("looksFinished(%q) = %v, want %v", c.line, got, c.want)
		}
	}
}

// Joining two fragments that arrived without a space between them.
func TestJoinKeepsMarksAndOpeningPunctuationAttached(t *testing.T) {
	cases := []struct{ left, right, want string }{
		// A Gujarati word split before its vowel sign: no space, or the sign
		// is drawn on a dotted circle.
		{"વધ્યુ", "ં છે.", "વધ્યું છે."},
		{"સ", "્ત", "સ્ત"},
		// Nor after a virama or a joiner: the next letter is the second
		// half of a conjunct.
		{"સ્", "ત્રી", "સ્ત્રી"},
		{"સ\u200d", "ત", "સ\u200dત"},
		// Spanish opening marks belong to the word after them.
		{"Dijo ¿", "Cómo?", "Dijo ¿Cómo?"},
		{"¡", "Hola!", "¡Hola!"},
		// Unchanged: Latin words still need the space, Hangul still does not.
		{"Hola", "amigo", "Hola amigo"},
		{"계획", "입니다.", "계획입니다."},
	}
	for _, c := range cases {
		if got := join(c.left, c.right); got != c.want {
			t.Errorf("join(%q, %q) = %q, want %q", c.left, c.right, got, c.want)
		}
	}
}
