package sandbox

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// MaxLogLine is the longest line DecodeLog keeps: a line is joined from partial records up to
// this size and cut there.
const MaxLogLine = 64 << 10

// DecodeResult says what DecodeLog wrote and whether it is the whole output.
type DecodeResult struct {
	// Bytes is the size of the plain text written.
	Bytes int64
	// Incomplete is true when the plain text lacks something the process wrote: a line was cut at
	// MaxLogLine, the budget ended the text, or a record could not be read. A check that passes
	// on incomplete output could have passed on a guess, so callers fail it.
	Incomplete bool
	// Reason says why, for the first cause found.
	Reason string
}

// DecodeLog turns a conmon k8s-file log (`<time> <stream> <P|F> <text>` per record, a line
// split over several `P` records and ended by an `F` one) into the plain text the process
// wrote, stdout and stderr in the order of the log. It reads without holding more than one
// line. The budget (0 means none) is a limit on the raw bytes read, so the work done is bounded
// by the size of the log, not by what the records decode to: at the record that passes it the
// decoding stops and the result is incomplete.
func DecodeLog(raw io.Reader, plain io.Writer, budget int64) (DecodeResult, error) {
	var (
		result   DecodeResult
		line     []byte // the logical line being joined from records
		lineCut  bool
		consumed int64 // raw bytes read so far
	)
	incomplete := func(reason string) {
		result.Incomplete = true
		if result.Reason == "" {
			result.Reason = reason
		}
	}
	emit := func() error {
		if _, err := plain.Write(append(line, '\n')); err != nil {
			return err
		}
		result.Bytes += int64(len(line)) + 1
		line, lineCut = line[:0], false
		return nil
	}
	overBudget := func() bool {
		if budget > 0 && consumed > budget {
			incomplete("the log is over its budget")
			return true
		}
		return false
	}

	reader := bufio.NewReaderSize(raw, 128<<10)
	for {
		record, err := reader.ReadSlice('\n')
		consumed += int64(len(record))
		tooLong := errors.Is(err, bufio.ErrBufferFull)
		if tooLong {
			incomplete("a record of the log is too long to read")
			for tooLong && !overBudget() { // the rest of the record is not needed
				var rest []byte
				rest, err = reader.ReadSlice('\n')
				consumed += int64(len(rest))
				tooLong = errors.Is(err, bufio.ErrBufferFull)
			}
			record = nil
		}
		if overBudget() {
			return result, nil
		}
		if len(record) > 0 {
			content, final, ok := parseRecord(bytes.TrimSuffix(record, []byte("\n")))
			if !ok {
				incomplete("a record of the log is malformed")
			} else {
				if room := MaxLogLine - len(line); len(content) > room {
					content, lineCut = content[:room], true
					incomplete("a line is longer than the decoder keeps and was cut")
				}
				line = append(line, content...)
				if final {
					if err := emit(); err != nil {
						return result, err
					}
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				return result, err
			}
			break
		}
	}
	// The process ended its output without a newline: the last partial record is still its text.
	if len(line) > 0 || lineCut {
		if err := emit(); err != nil {
			return result, err
		}
	}
	return result, nil
}

// parseRecord splits `<time> <stream> <P|F> <text>`; final is true for an `F` record.
func parseRecord(record []byte) (content []byte, final, ok bool) {
	fields := bytes.SplitN(record, []byte(" "), 4)
	if len(fields) < 3 || len(fields[2]) != 1 || (fields[2][0] != 'F' && fields[2][0] != 'P') {
		return nil, false, false
	}
	if len(fields) == 3 {
		return nil, fields[2][0] == 'F', true
	}
	return fields[3], fields[2][0] == 'F', true
}
