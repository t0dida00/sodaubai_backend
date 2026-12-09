package analysis

import (
	"strings"
	"unicode"
)

// Thresholds of the duplicate check, on how much of the shorter text's
// wording is found in the other one (0 to 1).
const (
	// SameText and above: the same content, no need to ask the model.
	SameText = 0.85
	// MaybeSame and above (below SameText): the model is asked whether one
	// repeats the other.
	MaybeSame = 0.2
	// MaxAsked is how many look-alikes the model is asked about for one post.
	MaxAsked = 3
	// minShingles: texts with fewer word triples than this are only
	// duplicates when identical; overlap of a few words means nothing.
	minShingles = 6
)

// shingles returns the set of word triples of text, ignoring case,
// punctuation and emoji, so the same text decorated differently still matches.
func shingles(text string) map[string]struct{} {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	set := make(map[string]struct{}, len(words))
	if len(words) > 0 && len(words) < 3 { // too short for a triple: the text itself
		set[strings.Join(words, " ")] = struct{}{}
	}
	for i := 0; i+3 <= len(words); i++ {
		set[words[i]+" "+words[i+1]+" "+words[i+2]] = struct{}{}
	}
	return set
}

// Overlap is the share of the shorter text's word triples found in the other
// text: 1 for the same text (or one quoted whole inside the other), near 0
// for unrelated texts. Texts too short to compare overlap only when their
// words are identical.
func Overlap(a, b map[string]struct{}) float64 {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) < minShingles {
		if len(a) != len(b) {
			return 0
		}
		for s := range a {
			if _, ok := b[s]; !ok {
				return 0
			}
		}
		if len(a) == 0 {
			return 0
		}
		return 1
	}
	shared := 0
	for s := range a {
		if _, ok := b[s]; ok {
			shared++
		}
	}
	return float64(shared) / float64(len(a))
}
