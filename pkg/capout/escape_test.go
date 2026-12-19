package capout

import (
	"strings"
	"testing"
)

func TestEscape(t *testing.T) {
	tests := []struct {
		name, text, keep, want string
	}{
		{"plain text stays", "héllo wörld", "", "héllo wörld"},
		{"an escape sequence", "a\x1b[2Jb", "", `a\u001b[2Jb`},
		{"a carriage return", "x\ry", "\n", `x\u000dy`},
		{"a kept newline", "a\nb", "\n", "a\nb"},
		{"a newline that is not kept", "a\nb", "", `a\u000ab`},
		{"a bidirectional override", "a\u202eb", "\n", `a\u202eb`},
		{"a C1 control", "a\u009bb", "", `a\u009bb`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Escape(tt.text, tt.keep); got != tt.want {
				t.Errorf("Escape(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

func TestOneLine(t *testing.T) {
	tests := []struct {
		name, text string
		max        int
		want       string
	}{
		{"short", "one line", 20, "one line"},
		{"line breaks become spaces", "a\nb\r\nc\td", 20, "a b c d"},
		{"unsafe characters are escaped", "a\x1bb", 20, `a\u001bb`},
		{"cut with an ellipsis", strings.Repeat("é", 50), 10, strings.Repeat("é", 7) + "..."},
		{"a tiny budget", "abcdef", 2, "ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OneLine(tt.text, tt.max); got != tt.want {
				t.Errorf("OneLine(%q, %d) = %q, want %q", tt.text, tt.max, got, tt.want)
			}
		})
	}
}
