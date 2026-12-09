package textmatch

import (
	"slices"
	"testing"

	"golang.org/x/text/unicode/norm"
)

// Cases mirror dramarada src/lib/text.test.ts; both must stay in sync.

func TestNormalize(t *testing.T) {
	cases := map[string]string{
		"Cầu Giấy": "cau giay",
		"Lừa đảo":  "lua dao",
		"Đà Nẵng":  "da nang",
		"  Shop  ": "shop",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func find(text, q string) []int {
	return Prepare(text).Find(ParseTerms(q)[0])
}

func assertHits(t *testing.T, label string, got, want []int) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func TestUnaccentedTermMatchesAnyDiacritics(t *testing.T) {
	assertHits(t, `"quan" in "Quán mẫu B"`, find("Quán mẫu B", "quan"), []int{0})
	assertHits(t, `"quan" in "Quận 7"`, find("Quận 7", "quan"), []int{0})
}

func TestAccentedTermMustMatchExactly(t *testing.T) {
	assertHits(t, `"quán" in "Quán mẫu B"`, find("Quán mẫu B", "quán"), []int{0})
	assertHits(t, `"quán" in "Quận 7"`, find("Quận 7", "quán"), nil)
	assertHits(t, `"đa" in "Đống Đa"`, find("Đống Đa", "đa"), []int{5})
	assertHits(t, `"đa" in "Đà Lạt"`, find("Đà Lạt", "đa"), nil)
	// Case-insensitive and Unicode-form-insensitive (NFD from the macOS keyboard).
	assertHits(t, `NFD "quán" in "QUÁN"`, find("QUÁN", norm.NFD.String("quán")), []int{0})
}

func TestSingleCharacterTermMustBeWholeWord(t *testing.T) {
	assertHits(t, `"a" in "Shop mẫu A"`, find("Shop mẫu A", "a"), []int{9})
	assertHits(t, `"a" in "hàng"`, find("hàng", "a"), nil)
}

func TestPhraseKeepsPerWordDiacriticsRule(t *testing.T) {
	assertHits(t, `"dong đa" in "Quận Đống Đa"`,
		Prepare("Quận Đống Đa").Find(Phrase(ParseTerms("dong đa"))), []int{5})
	assertHits(t, `"dong da" in "đóng cửa, Đà Lạt"`,
		Prepare("đóng cửa, Đà Lạt").Find(Phrase(ParseTerms("dong da"))), nil)
}

func TestParseTermsIgnoresExtraWhitespace(t *testing.T) {
	if got := len(ParseTerms("  cầu   giấy ")); got != 2 {
		t.Errorf("len = %d, want 2", got)
	}
	if got := len(ParseTerms("   ")); got != 0 {
		t.Errorf("len = %d, want 0", got)
	}
}
