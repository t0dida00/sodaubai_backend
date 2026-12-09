package httpx

import (
	"regexp"
	"strings"
)

// MsgCode is shown when a public form's text holds code.
const MsgCode = "Nội dung không được chứa mã HTML, JavaScript hay ký tự điều khiển"

// codePatterns are what a person writing about an incident never types but an
// injection attempt does: an HTML tag, comment or processing instruction, a
// script address, an inline event handler, a CSS expression.
var codePatterns = regexp.MustCompile(`(?i)` +
	`<\s*/?\s*[a-z][a-z0-9-]*[\s/>]` + // <script>, </div>, <img src=…, <svg/onload…
	`|<\s*[!?]` + // <!--, <!DOCTYPE, <?php
	`|(?:java|vb)script\s*:` + // javascript:alert(1)
	`|data\s*:\s*text/html` +
	`|\bon(?:error|load|unload|click|dblclick|auxclick|contextmenu|mouse[a-z]*|pointer[a-z]*|touch[a-z]*|key[a-z]*|focus[a-z]*|blur|change|input|submit|reset|select|scroll|wheel|resize|drag[a-z]*|drop|copy|cut|paste|play[a-z]*|pause|ended|toggle|begin|end|animation[a-z]*|transition[a-z]*|message|hashchange|popstate|pageshow|beforeunload|abort|show)\s*=` + // onerror=, onload=
	`|expression\s*\(`)

// HasCode reports whether text from a public form looks like code rather than
// words: HTML or script markup (see codePatterns), or invisible characters
// used to hide or reorder text (control characters other than tab and line
// breaks, and the bidirectional overrides). Pages escape everything they show
// anyway; this keeps such text out of the database in the first place.
func HasCode(text string) bool {
	if codePatterns.MatchString(text) {
		return true
	}
	return strings.ContainsFunc(text, func(r rune) bool {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return false
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			return true
		case (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f:
			return true
		}
		return false
	})
}

// AnyHasCode reports whether any of the texts looks like code.
func AnyHasCode(texts ...string) bool {
	for _, t := range texts {
		if HasCode(t) {
			return true
		}
	}
	return false
}
