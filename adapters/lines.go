package adapters

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// ReadLines calls fn for every line of r (without the trailing "\n" or
// "\r\n") until EOF. Unlike bufio.Scanner it never stops at an oversized
// line: lines longer than max bytes are skipped (onSkip, if set, gets their
// length) and reading continues, so an agent writing to the pipe is never
// left blocked on a reader that gave up. The slice passed to fn is only
// valid during the call.
func ReadLines(r io.Reader, max int, fn func([]byte), onSkip func(n int)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	n, skipping := 0, false
	for {
		chunk, err := br.ReadSlice('\n')
		n += len(chunk)
		if errors.Is(err, bufio.ErrBufferFull) {
			if !skipping {
				if n > max {
					skipping, buf = true, buf[:0]
				} else {
					buf = append(buf, chunk...)
				}
			}
			continue
		}
		if n > 0 {
			switch {
			case skipping || n > max:
				if onSkip != nil {
					onSkip(n)
				}
			default:
				line := chunk
				if len(buf) > 0 {
					buf = append(buf, chunk...)
					line = buf
				}
				line = bytes.TrimSuffix(line, []byte("\n"))
				fn(bytes.TrimSuffix(line, []byte("\r")))
			}
		}
		buf, n, skipping = buf[:0], 0, false
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
