package sandbox

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func record(stream, tag, text string) string {
	return "2026-12-20T09:28:40.345372921+01:00 " + stream + " " + tag + " " + text + "\n"
}

func TestDecodeLog(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		budget     int64
		want       string
		incomplete bool
		reason     string
	}{
		{"empty", "", 0, "", false, ""},
		{"lines of both streams in order", record("stdout", "F", "one") + record("stderr", "F", "two") + record("stdout", "F", "three"), 0, "one\ntwo\nthree\n", false, ""},
		{"partial records are joined", record("stdout", "P", "ab") + record("stdout", "P", "cd") + record("stdout", "F", "ef"), 0, "abcdef\n", false, ""},
		{"empty line", record("stdout", "F", "") + record("stdout", "F", "x"), 0, "\nx\n", false, ""},
		{"empty line without trailing space", "2026-12-20T09:28:40+01:00 stdout F\n", 0, "\n", false, ""},
		{"unterminated last line is kept", record("stdout", "F", "a") + record("stdout", "P", "tail"), 0, "a\ntail\n", false, ""},
		{"text with spaces and a record-like text", record("stdout", "F", "x stdout F y"), 0, "x stdout F y\n", false, ""},
		{"malformed record", "garbage\n" + record("stdout", "F", "ok"), 0, "ok\n", true, "malformed"},
		{"bad tag", "2026-12-20T09:28:40+01:00 stdout X text\n" + record("stdout", "F", "ok"), 0, "ok\n", true, "malformed"},
		{"budget ends the text at a record", record("stdout", "F", "aaaa") + record("stdout", "F", "bbbb") + record("stdout", "F", "cc"), 2 * int64(len(record("stdout", "F", "aaaa"))), "aaaa\nbbbb\n", true, "budget"},
		{"budget just fits", record("stdout", "F", "aaaa") + record("stdout", "F", "bbbb"), 2 * int64(len(record("stdout", "F", "aaaa"))), "aaaa\nbbbb\n", false, ""},
		{"budget is raw bytes: a record of metadata alone passes it", record("stdout", "F", "a") + record("stdout", "F", "b"), 60, "a\n", true, "budget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var plain bytes.Buffer
			got, err := DecodeLog(strings.NewReader(tt.raw), &plain, tt.budget)
			if err != nil {
				t.Fatal(err)
			}
			if plain.String() != tt.want || got.Incomplete != tt.incomplete || !strings.Contains(got.Reason, tt.reason) || got.Bytes != int64(len(tt.want)) {
				t.Errorf("got %q %+v, want %q incomplete=%v reason~%q", plain.String(), got, tt.want, tt.incomplete, tt.reason)
			}
		})
	}
}

func TestDecodeLogCutsALongLineAndKeepsTheNext(t *testing.T) {
	var raw strings.Builder
	for range 20 { // 20 partial records of 8 KiB: 160 KiB in one line
		raw.WriteString(record("stdout", "P", strings.Repeat("x", 8<<10)))
	}
	raw.WriteString(record("stdout", "F", "end"))
	raw.WriteString(record("stdout", "F", "next"))

	var plain bytes.Buffer
	got, err := DecodeLog(strings.NewReader(raw.String()), &plain, 0)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(plain.String(), "\n"), "\n")
	if len(lines) != 2 || len(lines[0]) != MaxLogLine || lines[1] != "next" || !got.Incomplete || !strings.Contains(got.Reason, "cut") {
		t.Errorf("lines = %d (first %d bytes), result %+v", len(lines), len(lines[0]), got)
	}
}

func TestDecodeLogSurvivesARecordLongerThanTheReadBuffer(t *testing.T) {
	raw := record("stdout", "F", strings.Repeat("y", 300<<10)) + record("stdout", "F", "after")
	var plain bytes.Buffer
	got, err := DecodeLog(strings.NewReader(raw), &plain, 0)
	if err != nil || plain.String() != "after\n" || !got.Incomplete {
		t.Errorf("got %q %+v, %v", plain.String(), got, err)
	}
}

// A partial record that never ends costs only what the budget allows to be read, however long the
// log is.
func TestDecodeLogBudgetBoundsTheScanOfAnEndlessRecord(t *testing.T) {
	endless := io.MultiReader(strings.NewReader(record("stdout", "F", "start")), &countingZeros{})
	var plain bytes.Buffer
	reader := &countingReader{r: endless}
	got, err := DecodeLog(reader, &plain, 1<<20)
	if err != nil || !got.Incomplete || plain.String() != "start\n" {
		t.Errorf("got %q %+v, %v", plain.String(), got, err)
	}
	if reader.n > 2<<20 {
		t.Errorf("read %d bytes for a budget of %d", reader.n, 1<<20)
	}
}

type countingZeros struct{}

func (countingZeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
