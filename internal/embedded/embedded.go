// Package embedded has the built module and the native program for the platform
// that the caller is built for. A source tree without built files compiles too,
// and has only placeholders.
package embedded

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"runtime"
	"strings"
)

var (
	// ErrMissing means that this source tree has no built files.
	ErrMissing = errors.New("nothing is embedded")
	// ErrDamaged means that a built file is not the one in SHA256SUMS.
	ErrDamaged = errors.New("an embedded file is damaged")
)

// maxSize is far above the size of any built file. It limits what a damaged file
// can unpack to.
const maxSize = 64 << 20

//go:embed SHA256SUMS
var sums string

//go:embed files/module
var module embed.FS

// File is one built file.
type File struct {
	files fs.FS
	sums  string
	// name is the path below the folder "files", without ".gz".
	name string
}

// Module returns the WebAssembly module.
func Module() File {
	return File{files: module, sums: sums, name: "module/mediabox.wasm"}
}

// Program returns the native program for this platform.
func Program() File {
	name := runtime.GOOS + "_" + runtime.GOARCH + "/mediabox"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return File{files: program, sums: sums, name: name}
}

// Sum returns the SHA-256 that the unpacked file must have.
func (f File) Sum() ([sha256.Size]byte, error) { return f.sum(f.name) }

// sum returns the checksum in the list for a path below the folder "files".
func (f File) sum(path string) ([sha256.Size]byte, error) {
	for line := range strings.Lines(f.sums) {
		text, name, ok := strings.Cut(strings.TrimSpace(line), "  ")
		if !ok || name != path && !strings.HasSuffix(name, "/"+path) {
			continue
		}
		sum, err := hex.DecodeString(text)
		if err != nil || len(sum) != sha256.Size {
			break
		}
		return [sha256.Size]byte(sum), nil
	}
	return [sha256.Size]byte{}, ErrDamaged
}

// Check says if Load would return the file, without unpacking it.
func (f File) Check() error {
	packed, err := f.packed()
	if err != nil {
		return err
	}
	want, err := f.sum(f.name + ".gz")
	if err != nil {
		return err
	}
	if sha256.Sum256(packed) != want {
		return ErrDamaged
	}
	return nil
}

func (f File) packed() ([]byte, error) {
	packed, err := fs.ReadFile(f.files, "files/"+f.name+".gz")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMissing
	}
	return packed, err
}

// Load unpacks the file and checks it.
func (f File) Load() ([]byte, error) {
	packed, err := f.packed()
	if err != nil {
		return nil, err
	}
	want, err := f.Sum()
	if err != nil {
		return nil, err
	}
	unpacker, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, ErrDamaged
	}
	data, err := io.ReadAll(io.LimitReader(unpacker, maxSize))
	if err != nil || sha256.Sum256(data) != want {
		return nil, ErrDamaged
	}
	return data, nil
}
