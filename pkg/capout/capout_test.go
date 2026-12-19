package capout

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCap(t *testing.T) {
	const marker = "the full output is in the run folder]\n"
	tests := []struct {
		name     string
		output   string
		maxLines int
		maxBytes int
		want     string
		wantCut  bool
	}{
		{name: "empty", output: "", maxLines: 3, maxBytes: 100, want: ""},
		{name: "fits", output: "a\nb\n", maxLines: 3, maxBytes: 100, want: "a\nb\n"},
		{name: "fits without trailing newline", output: "a\nb", maxLines: 2, maxBytes: 100, want: "a\nb"},
		{
			name: "too many lines", output: "1\n2\n3\n4\n", maxLines: 2, maxBytes: 100, wantCut: true,
			want: "[cut 2 lines, 4 bytes at the start; " + marker + "3\n4\n",
		},
		{
			name: "too many bytes", output: "aaaa\nbbbb\ncccc\n", maxLines: 10, maxBytes: 9, wantCut: true,
			want: "[cut 2 lines, 10 bytes at the start; " + marker + "cccc\n",
		},
		{
			name: "one line longer than the byte limit", output: "0123456789\n", maxLines: 10, maxBytes: 5, wantCut: true,
			want: "[cut 0 lines, 6 bytes at the start; " + marker + "6789\n",
		},
		{
			name: "cut inside a multi-byte character", output: "aéé\n", maxLines: 10, maxBytes: 4, wantCut: true,
			want: "[cut 0 lines, 3 bytes at the start; " + marker + "é\n",
		},
		{
			name: "byte limit of one leaves only the newline", output: "abc\n", maxLines: 10, maxBytes: 1, wantCut: true,
			want: "[cut 0 lines, 3 bytes at the start; " + marker + "\n",
		},
		{
			name: "byte limit of two keeps one character", output: "abc\n", maxLines: 10, maxBytes: 2, wantCut: true,
			want: "[cut 0 lines, 2 bytes at the start; " + marker + "c\n",
		},
		{
			name: "multi-byte character that does not fit is dropped", output: "éa\n", maxLines: 10, maxBytes: 2, wantCut: true,
			want: "[cut 0 lines, 2 bytes at the start; " + marker + "a\n",
		},
		{name: "line limit of one", output: "a\nb\n", maxLines: 1, maxBytes: 10, wantCut: true, want: "[cut 1 lines, 2 bytes at the start; " + marker + "b\n"},
		{name: "no limits", output: "1\n2\n3\n", want: "1\n2\n3\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := Cap([]byte(tt.output), tt.maxLines, tt.maxBytes)
			if got != tt.want || cut != tt.wantCut {
				t.Errorf("Cap() = %q, %v; want %q, %v", got, cut, tt.want, tt.wantCut)
			}
			if !utf8.ValidString(got) {
				t.Errorf("Cap() result is not valid UTF-8: %q", got)
			}
		})
	}
}

func TestCapKeepsTheEnd(t *testing.T) {
	var log strings.Builder
	for range 1000 {
		log.WriteString("noise line\n")
	}
	log.WriteString("FAIL: the real problem\n")

	got, cut := Cap([]byte(log.String()), 40, 4096)
	if !cut || !strings.HasSuffix(got, "FAIL: the real problem\n") {
		t.Errorf("the end of the log must survive, got %q", got)
	}
	if n := strings.Count(got, "\n"); n != 41 { // 40 lines plus the marker
		t.Errorf("got %d lines, want 41", n)
	}
}

func TestLastLine(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   string
	}{
		{"empty", "", ""},
		{"only blanks", "\n  \n\t\n", ""},
		{"single line", "OK", "OK"},
		{"trailing newline", "first\nOK\n", "OK"},
		{"skips blank lines at the end", "first\nOK  \n\n \n", "OK"},
		{"keeps leading space", "a\n  indented \r\n", "  indented"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LastLine([]byte(tt.output)); got != tt.want {
				t.Errorf("LastLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTruncateBytes(t *testing.T) {
	tests := []struct {
		text string
		size int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 2, "ab"},
		{"abc", 0, ""},
		{"abc", -3, ""},
		{"aéb", 2, "a"}, // the cut would fall inside é
		{"aéb", 3, "aé"},
	}
	for _, tt := range tests {
		if got := TruncateBytes(tt.text, tt.size); got != tt.want {
			t.Errorf("TruncateBytes(%q, %d) = %q, want %q", tt.text, tt.size, got, tt.want)
		}
	}
}
