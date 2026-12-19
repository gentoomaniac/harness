// Package execx parses and vets command lines, runs commands and starts detached jobs. The
// harness runs every command itself, so this package is the safety boundary of design.md §7.
package execx

import (
	"errors"
	"fmt"
	"strings"
)

// shellOnlyChars are characters that mean something to a shell. The harness has no shell and
// never expands anything, so outside quotes they are refused instead of silently kept literal.
const shellOnlyChars = "|;&<>$`\n()*?\\"

// Split breaks a command line into words: whitespace separates words, single quotes keep
// everything literal, double quotes keep everything literal except the escapes \" and \\.
// Shell syntax outside quotes (shellOnlyChars, and ~ at the start of a word) is an error.
func Split(cmdline string) ([]string, error) {
	var (
		words   []string
		word    strings.Builder
		inWord  bool // true after a quote too, so '' is an empty word
		inQuote rune // 0, '\'' or '"'
	)
	runes := []rune(cmdline)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case inQuote == '\'':
			if r == '\'' {
				inQuote = 0
			} else {
				word.WriteRune(r)
			}
		case inQuote == '"':
			switch {
			case r == '"':
				inQuote = 0
			case r == '\\' && i+1 < len(runes) && (runes[i+1] == '"' || runes[i+1] == '\\'):
				i++
				word.WriteRune(runes[i])
			default:
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			inQuote, inWord = r, true
		case r == ' ' || r == '\t' || r == '\r':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case strings.ContainsRune(shellOnlyChars, r):
			return nil, fmt.Errorf("shell syntax %s is not allowed outside quotes (no shell, no expansion)", describeRune(r))
		case r == '~' && !inWord:
			return nil, errors.New("shell syntax ~ is not allowed at the start of a word (no expansion)")
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inQuote != 0 {
		return nil, fmt.Errorf("unterminated %c quote", inQuote)
	}
	if inWord {
		words = append(words, word.String())
	}
	if len(words) == 0 {
		return nil, errors.New("empty command")
	}
	return words, nil
}

func describeRune(r rune) string {
	if r == '\n' {
		return "newline"
	}
	return fmt.Sprintf("%q", string(r))
}
