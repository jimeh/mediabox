package main

import (
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"
)

var (
	errFolder    = errors.New("it is a folder")
	errIrregular = errors.New("it is not a regular file")
)

// open opens a regular file and returns its size. It never waits for the other
// end of a pipe.
func open(name string) (io.ReaderAt, int64, error) {
	mode := os.O_RDONLY
	if runtime.GOOS != "windows" {
		mode |= syscall.O_NONBLOCK
	}
	file, err := os.OpenFile(name, mode, 0)
	if err != nil {
		return nil, 0, err
	}
	// What was opened is what counts, because the path can change its meaning.
	info, err := file.Stat()
	switch {
	case err != nil:
	case info.IsDir():
		err = errFolder
	case !info.Mode().IsRegular():
		err = errIrregular
	default:
		return file, info.Size(), nil
	}
	// Nothing has read from it, so this does not wait. The error says more.
	_ = file.Close()
	return nil, 0, err
}
