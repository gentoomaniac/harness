package capout

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastLineOfFile(t *testing.T) {
	tests := []struct {
		name, content, want string
		limit               int
		err                 error
	}{
		{"empty", "", "", 100, nil},
		{"blank only", "\n \n\t\n", "", 100, nil},
		{"no newline", "only", "only", 100, nil},
		{"trailing blanks", "a\nb  \n\n \n", "b", 100, nil},
		{"line over several chunks", "first\n" + strings.Repeat("y", 300<<10) + "\n", strings.Repeat("y", 300<<10), 1 << 20, nil},
		{"single long line", strings.Repeat("z", 200<<10), strings.Repeat("z", 200<<10), 1 << 20, nil},
		{"over the limit", "a\n" + strings.Repeat("y", 101) + "\n", "", 100, ErrLineTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := LastLineOfFile(path, tt.limit)
			if !errors.Is(err, tt.err) || got != tt.want {
				t.Errorf("LastLineOfFile = %.30q, %v; want %.30q, %v", got, err, tt.want, tt.err)
			}
			if tt.err == nil && got != LastLine([]byte(tt.content)) {
				t.Errorf("differs from LastLine")
			}
		})
	}
}
