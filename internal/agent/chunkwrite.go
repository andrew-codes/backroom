package agent

import "io"

// writeChunked writes all of b by calling write with at most max bytes at a
// time and waiting for each call to finish before the next. It returns the
// bytes written; a write that makes no progress is io.ErrShortWrite.
//
// A real COM port needs it (see commWriteChunk in serial_windows.go): the
// virtual UART of Hyper-V silently drops bytes of a single WriteFile that
// spans more than a few FIFO fills.
func writeChunked(write func([]byte) (int, error), b []byte, max int) (int, error) {
	total := 0
	for len(b) > 0 {
		chunk := b
		if max > 0 && len(chunk) > max {
			chunk = chunk[:max]
		}
		n, err := write(chunk)
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		b = b[n:]
	}
	return total, nil
}
