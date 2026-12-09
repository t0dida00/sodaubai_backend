package analysis

import (
	"strings"
	"unicode"

	"dramadar-backend/internal/textmatch"
)

// The duplicate check by who and where: two posts of the same day that name
// the same person, shop or organization (initials included: "LTN" is "Lưu Thị
// Nhi") and happened in the same place are look-alikes, whatever their
// wording; the repost judge then says whether they tell the same story.

// honorifics are left out at the start of a name: "chị Lưu Thị Nhi" is "Lưu Thị Nhi".
var honorifics = map[string]bool{
	"anh": true, "chi": true, "ong": true, "ba": true, "co": true, "chu": true, "bac": true,
	"be": true, "chau": true, "em": true, "ban": true, "di": true, "thim": true, "mo": true,
}

// nameTokens is a name as folded words (no diacritics, lower case), honorific
// dropped. A compact abbreviation ("LTN", "L.T.N") becomes one letter per word.
func nameTokens(name string) []string {
	fields := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(fields) > 1 && honorifics[textmatch.Normalize(fields[0])] {
		fields = fields[1:]
	}
	// "LTN": one all-capital word of 2 to 5 letters is initials
	if len(fields) == 1 {
		if w := []rune(fields[0]); len(w) >= 2 && len(w) <= 5 && strings.ToUpper(fields[0]) == fields[0] && unicode.IsLetter(w[0]) {
			fields = nil
			for _, r := range w {
				fields = append(fields, string(r))
			}
		}
	}
	tokens := make([]string, 0, len(fields))
	for _, f := range fields {
		if t := textmatch.Normalize(f); t != "" {
			tokens = append(tokens, t)
		}
	}
	return tokens
}

// SameName reports whether two names are the same person, shop or
// organization: the same words, or the same words where some are written as
// initials ("LTN", "L.T.N", "Lưu T. N." are all "Lưu Thị Nhi"). A name of one
// word only matches the same word.
func SameName(a, b string) bool {
	ta, tb := nameTokens(a), nameTokens(b)
	if len(ta) == 0 || len(ta) != len(tb) {
		return false
	}
	initials := 0
	for i := range ta {
		x, y := ta[i], tb[i]
		switch {
		case x == y:
		case len([]rune(x)) == 1 && strings.HasPrefix(y, x), len([]rune(y)) == 1 && strings.HasPrefix(x, y):
			initials++
		default:
			return false
		}
	}
	// One word written as an initial on one side only means nothing ("A" vs "An")
	return initials == 0 || len(ta) >= 2
}

// sharedName reports whether two lists of participants name someone in common.
func sharedName(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if SameName(x, y) {
				return true
			}
		}
	}
	return false
}

// placeAliases are the other names of the same city, written folded without spaces or dots.
var placeAliases = map[string]string{
	"saigon": "hcm", "sg": "hcm", "hcm": "hcm", "tphcm": "hcm", "hochiminh": "hcm", "tphochiminh": "hcm",
	"thanhphohochiminh": "hcm", "hcmc": "hcm",
	"hanoi": "hanoi", "hn": "hanoi", "tphanoi": "hanoi", "thudohanoi": "hanoi", "thanhphohanoi": "hanoi",
	"danang": "danang", "tpdanang": "danang", "thanhphodanang": "danang",
	"haiphong": "haiphong", "tphaiphong": "haiphong",
	"cantho": "cantho", "tpcantho": "cantho",
}

// placeParts is a location as its comma-separated parts, each folded without
// spaces or dots and with a city's other names merged ("Quận 3, TP.HCM" →
// ["quan3", "hcm"]); a province's "tỉnh" is dropped.
func placeParts(location string) []string {
	var parts []string
	for _, part := range strings.Split(location, ",") {
		var b strings.Builder
		for _, r := range textmatch.Normalize(part) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
		p := strings.TrimPrefix(b.String(), "tinh")
		if alias, ok := placeAliases[p]; ok {
			p = alias
		}
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// SamePlace reports whether two locations are the same place: they share a
// part once the other names of a city are merged ("Sài Gòn" and "Quận 3,
// TP.HCM"; "Quận 3" and "Quận 3, TP.HCM"). An empty location is no place.
func SamePlace(a, b string) bool {
	pa, pb := placeParts(a), placeParts(b)
	for _, x := range pa {
		for _, y := range pb {
			if x == y {
				return true
			}
		}
	}
	return false
}
