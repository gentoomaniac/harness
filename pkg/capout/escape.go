package capout

import (
	"fmt"
	"strings"
	"unicode"
)

// IsUnsafe reports whether printing r could act on a terminal or hide text: control characters
// (escape sequences, carriage returns), format characters (bidirectional overrides) and line
// and paragraph separators.
func IsUnsafe(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' '
}

// Escape replaces every unsafe character of text by a visible \uXXXX, except those listed in
// keep (say "\n" where a text may span lines). Command output and model answers are not
// trusted, and the harness prints them.
func Escape(text, keep string) string {
	var out strings.Builder
	for _, r := range text {
		if IsUnsafe(r) && !strings.ContainsRune(keep, r) {
			fmt.Fprintf(&out, `\u%04x`, r)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// OneLine makes text fit on one line of at most maxRunes characters: line breaks and tabs turn
// into spaces, other unsafe characters are escaped, and a longer text is cut and ends in "...".
func OneLine(text string, maxRunes int) string {
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(text)
	runes := []rune(strings.TrimSpace(Escape(text, "")))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	if maxRunes <= len("...") {
		return string(runes[:max(maxRunes, 0)])
	}
	return string(runes[:maxRunes-len("...")]) + "..."
}
