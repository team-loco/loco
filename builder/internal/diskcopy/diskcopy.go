// Package diskcopy copies streams to files within a small memory limit.
package diskcopy

import (
	"io"
	"os"
)

// flushBytes bounds a file's unwritten data, which counts toward the container's memory limit.
const flushBytes = 8 << 20

// Copy copies body to out and flushes out to disk after every flushBytes.
func Copy(out *os.File, body io.Reader) (int64, error) {
	var written int64
	for {
		n, err := io.Copy(out, io.LimitReader(body, flushBytes))
		written += n
		if err != nil || n < flushBytes {
			return written, err
		}
		if err := out.Sync(); err != nil {
			return written, err
		}
	}
}
