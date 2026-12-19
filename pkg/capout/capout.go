// Package capout shortens command output before it goes to a model or an incident file.
//
// The end of a log is what matters (the failure, the summary line), so the cap keeps the last
// lines and cuts the start.
package capout

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Cap keeps at most maxLines lines and maxBytes bytes from the end of output. The cut is made
// at a line boundary, or at a UTF-8 boundary when the last line alone is longer than maxBytes.
// It reports whether anything was cut; if so, the result starts with a one-line marker, which
// is not counted against the limits. A limit of zero or less means no limit on that axis.
func Cap(output []byte, maxLines, maxBytes int) (string, bool) {
	text := string(output)
	body := strings.TrimSuffix(text, "\n")
	lines := strings.Split(body, "\n")

	keptLines, keptBytes := 0, 0
	for i := len(lines) - 1; i >= 0; i-- {
		lineBytes := len(lines[i]) + 1 // the newline that ends it
		if maxLines > 0 && keptLines == maxLines {
			break
		}
		if maxBytes > 0 && keptBytes+lineBytes > maxBytes {
			break
		}
		keptLines++
		keptBytes += lineBytes
	}

	var kept string
	if keptLines > 0 {
		kept = strings.Join(lines[len(lines)-keptLines:], "\n")
	} else {
		kept = tailAtRuneBoundary(lines[len(lines)-1], maxBytes)
		keptLines = 1
	}
	if len(kept) == len(body) {
		return text, false
	}

	marker := fmt.Sprintf("[cut %d lines, %d bytes at the start; the full output is in the run folder]\n",
		len(lines)-keptLines, len(body)-len(kept))
	return marker + kept + "\n", true
}

// tailAtRuneBoundary returns the end of line that fits into maxBytes together with the newline
// Cap appends, moved forward to the start of a character.
func tailAtRuneBoundary(line string, maxBytes int) string {
	start := max(len(line)-(maxBytes-1), 0)
	for start < len(line) && !utf8.RuneStart(line[start]) {
		start++
	}
	return line[start:]
}

// LastLine returns the last line of output that is not blank, without trailing whitespace.
// It returns "" when there is none.
func LastLine(output []byte) string {
	lines := strings.Split(string(output), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimRightFunc(lines[i], unicode.IsSpace); line != "" {
			return line
		}
	}
	return ""
}
