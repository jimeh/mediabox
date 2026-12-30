// Package embedded knows the built files of this version: their checksums, which
// are embedded here, and where each file is in a folder or file system that has
// them. It has none of the files itself.
package embedded

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"runtime"
	"strings"
)

var (
	// ErrMissing means that a built file is not there.
	ErrMissing = errors.New("a built file is missing")
	// ErrDamaged means that a built file is not the one in SHA256SUMS.
	ErrDamaged = errors.New("a built file is damaged, or of another version")
)

// MaxSize is far above the size of any built file, packed or not. It limits how
// much of a wrong file is read or downloaded, and what it can unpack to.
const MaxSize = 64 << 20

//go:embed SHA256SUMS
var sums string

// ModulePath is the path of the packed module.
const ModulePath = "module/mediabox.wasm.gz"

// Platforms are those that have a native program, as GOOS/GOARCH.
var Platforms = []string{
	"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64",
}

// ProgramPath returns the path of the packed native program for a platform.
func ProgramPath(goos, goarch string) string {
	path := goos + "_" + goarch + "/mediabox"
	if goos == "windows" {
		path += ".exe"
	}
	return path + ".gz"
}

// PackedSum returns the SHA-256 that the packed file with this path must have.
func PackedSum(path string) ([sha256.Size]byte, error) { return find(sums, path) }

// Release returns the tag of the GitHub release that has the files. It comes from
// their checksums, so versions with the same files use the same release.
func Release() string { return release(sums) }

func release(sums string) string {
	sum := sha256.Sum256([]byte(sums))
	return "built-" + hex.EncodeToString(sum[:8])
}

// File is one built file.
type File struct {
	files fs.FS
	sums  string
	// path is that of the packed file, which ends in ".gz".
	path string
}

// Module returns the WebAssembly module. Without files, it is missing.
func Module(files fs.FS) File {
	return File{files: files, sums: sums, path: ModulePath}
}

// Program returns the native program for this platform. Without files, it is
// missing.
func Program(files fs.FS) File {
	return File{files: files, sums: sums, path: ProgramPath(runtime.GOOS, runtime.GOARCH)}
}

// Sum returns the SHA-256 that the unpacked file must have.
func (f File) Sum() ([sha256.Size]byte, error) {
	return find(f.sums, strings.TrimSuffix(f.path, ".gz"))
}

// find returns the checksum in a list for a path, which is only the end of the one
// in the list.
func find(sums, path string) ([sha256.Size]byte, error) {
	for line := range strings.Lines(sums) {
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
	want, err := find(f.sums, f.path)
	if err != nil {
		return err
	}
	if sha256.Sum256(packed) != want {
		return ErrDamaged
	}
	return nil
}

func (f File) packed() ([]byte, error) {
	if f.files == nil {
		return nil, ErrMissing
	}
	file, err := f.files.Open(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }() // it was only read
	packed, err := io.ReadAll(io.LimitReader(file, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(packed) > MaxSize {
		return nil, ErrDamaged
	}
	return packed, nil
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
	data, err := io.ReadAll(io.LimitReader(unpacker, MaxSize))
	if err != nil || sha256.Sum256(data) != want {
		return nil, ErrDamaged
	}
	return data, nil
}
