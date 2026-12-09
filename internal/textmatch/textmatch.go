// Package textmatch implements the Vietnamese keyword matching rules shared
// with the frontend (port of dramarada src/lib/text.ts — keep them in sync):
//
//   - a term typed without diacritics matches any diacritics ("quan" → "Quán", "Quận");
//   - a term typed with diacritics (including "đ") must match them exactly ("quán" ≠ "Quận");
//   - a 1-character term must be a whole word ("a" matches "Shop mẫu A", not "hàng");
//   - matching is case-insensitive and Unicode-form-insensitive (NFC/NFD).
//
// Positions are counted in runes (characters), never bytes.
package textmatch

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Normalize strips Vietnamese diacritics, lowercases and trims text, for
// diacritic-insensitive comparison and for the folded search column.
func Normalize(text string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(text) {
		if isCombiningMark(r) {
			continue
		}
		b.WriteRune(foldBase(r))
	}
	return strings.TrimSpace(b.String())
}

// isCombiningMark reports whether r is in the combining diacritical marks
// block (U+0300–U+036F), which is what NFD splits Vietnamese marks into.
func isCombiningMark(r rune) bool {
	return r >= 0x0300 && r <= 0x036F
}

// foldBase maps đ/Đ to d and lowercases.
func foldBase(r rune) rune {
	if r == 'đ' || r == 'Đ' {
		return 'd'
	}
	return unicode.ToLower(r)
}

// foldRune strips the diacritics of a single (lowercase, NFC) character,
// always returning exactly one rune so folded positions match the original.
func foldRune(r rune) rune {
	for _, d := range norm.NFD.String(string(r)) {
		if !isCombiningMark(d) {
			return foldBase(d)
		}
	}
	return r
}

// toChars returns the lowercase NFC characters of text.
func toChars(text string) []rune {
	chars := []rune(norm.NFC.String(text))
	for i, r := range chars {
		chars[i] = unicode.ToLower(r)
	}
	return chars
}

func foldChars(chars []rune) []rune {
	folded := make([]rune, len(chars))
	for i, r := range chars {
		folded[i] = foldRune(r)
	}
	return folded
}

// Term is a keyword prepared for matching.
type Term struct {
	// Folded is the diacritic-stripped, lowercase form.
	Folded []rune
	// Exact[k] is the accented character that must match exactly at position
	// k, or 0 if that position matches regardless of diacritics. For words
	// typed without diacritics, every entry is 0.
	Exact []rune
}

// Len returns the length of the term in characters.
func (t Term) Len() int { return len(t.Folded) }

// ParseTerms splits a query into whitespace-separated terms.
func ParseTerms(query string) []Term {
	words := strings.Fields(query)
	terms := make([]Term, 0, len(words))
	for _, word := range words {
		chars := toChars(word)
		folded := foldChars(chars)
		accented := false
		for i := range chars {
			if chars[i] != folded[i] {
				accented = true
				break
			}
		}
		exact := make([]rune, len(chars))
		if accented {
			copy(exact, chars)
		}
		terms = append(terms, Term{Folded: folded, Exact: exact})
	}
	return terms
}

// Phrase joins terms into one contiguous phrase (words separated by exactly
// one space); each word keeps its own diacritics rule.
func Phrase(terms []Term) Term {
	var p Term
	for i, t := range terms {
		if i > 0 {
			p.Folded = append(p.Folded, ' ')
			p.Exact = append(p.Exact, 0)
		}
		p.Folded = append(p.Folded, t.Folded...)
		p.Exact = append(p.Exact, t.Exact...)
	}
	return p
}

// Text is a string prepared for repeated searching: its lowercase characters
// and a same-length diacritic-stripped copy.
type Text struct {
	chars  []rune
	folded []rune
}

// Prepare prepares text for Find.
func Prepare(text string) Text {
	chars := toChars(text)
	return Text{chars: chars, folded: foldChars(chars)}
}

func isWordChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// Fold returns the diacritic-stripped lowercase form of text, character for
// character. Any term found by Find is a substring of Fold(text) equal to
// string(term.Folded), which makes it a safe database prefilter.
func Fold(text string) string {
	return string(Prepare(text).folded)
}

// Find returns the positions (in characters) of every occurrence of term.
func (t Text) Find(term Term) []int {
	var hits []int
	n := term.Len()
	if n == 0 {
		return hits
	}
	for i := 0; i+n <= len(t.folded); i++ {
		if !runesEqual(t.folded[i:i+n], term.Folded) {
			continue
		}
		if n == 1 && ((i > 0 && isWordChar(t.chars[i-1])) || (i+1 < len(t.chars) && isWordChar(t.chars[i+1]))) {
			continue
		}
		if t.matchesExact(i, term) {
			hits = append(hits, i)
		}
	}
	return hits
}

// Contains reports whether term occurs at least once.
func (t Text) Contains(term Term) bool {
	return len(t.Find(term)) > 0
}

func (t Text) matchesExact(at int, term Term) bool {
	for k, r := range term.Exact {
		if r != 0 && t.chars[at+k] != r {
			return false
		}
	}
	return true
}

func runesEqual(a, b []rune) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
