package mediabox

import (
	"context"
	"io"
	"strings"
)

// Source is the file that a run reads.
type Source struct {
	// Size is the size of the file in bytes, which must not change during the
	// run.
	Size int64
	// Extension is an optional hint for streams without a container, such as "ts"
	// or ".ts". Only ASCII letters and digits can be a hint, at most 8. Anything
	// else is ignored, so the end of any file name can be used here.
	Extension string
	// ReadAt works like the method of io.ReaderAt. It is called for one part of
	// the file after another, of at most 256 KiB, and never for bytes outside of
	// Size. It is called on a goroutine of its own, and its context ends with the
	// run.
	//
	// A run never waits for ReadAt longer than its limits allow. If ReadAt does
	// not return then, its goroutine and up to 256 KiB of memory stay until it
	// does, and its result is ignored. What ReadAt needs must stay usable until
	// then, also after Engine.Close.
	//
	// A panic in ReadAt ends the whole program, because the caller of the run
	// cannot recover what happens on another goroutine.
	ReadAt func(ctx context.Context, p []byte, off int64) (int, error)
}

// FromReaderAt returns a source that reads from r, such as an *os.File. A read
// from r cannot be interrupted, but a run does not wait for it after its end.
func FromReaderAt(r io.ReaderAt, size int64) Source {
	return Source{
		Size: size,
		ReadAt: func(_ context.Context, p []byte, off int64) (int, error) {
			return r.ReadAt(p, off)
		},
	}
}

// extension returns the hint as a number with the first character in the lowest
// byte, or 0 if there is none.
func (s Source) extension() uint64 {
	text := strings.TrimPrefix(s.Extension, ".")
	if len(text) > 8 {
		return 0
	}
	var n uint64
	for i := range len(text) {
		c := text[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return 0
		}
		n |= uint64(c) << (8 * i)
	}
	return n
}
