package embedded

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoad(t *testing.T) {
	const name = "module/mediabox.wasm"
	const path = name + ".gz"
	const long = "internal/embedded/files/" + name
	pack := func(data []byte) *fstest.MapFile {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return &fstest.MapFile{Data: b.Bytes()}
	}
	line := func(data []byte, name string) string {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:]) + "  " + name + "\n"
	}
	good := []byte("a module")
	packed := pack(good)
	cut := &fstest.MapFile{Data: packed.Data[:len(packed.Data)-6]}
	sums := line([]byte("another file"), "linux_amd64/mediabox") + line(packed.Data, path) + line(good, name)

	for _, test := range []struct {
		name string
		file *fstest.MapFile
		sums string
		want error
	}{
		{"a good file", packed, sums, nil},
		{"longer paths in the list", packed, line(packed.Data, long+".gz") + line(good, long), nil},
		{"an empty folder", nil, sums, ErrMissing},
		{"another content", pack([]byte("other")), sums, ErrDamaged},
		{"cut off", cut, sums, ErrDamaged},
		{"not compressed", &fstest.MapFile{Data: good}, sums, ErrDamaged},
		{"no checksum", packed, "", ErrDamaged},
		{"half a checksum", packed, "abcd  " + name + "\nabcd  " + name + ".gz\n", ErrDamaged},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := fstest.MapFS{}
			if test.file != nil {
				files[path] = test.file
			}
			file := File{files: files, sums: test.sums, path: path}
			if err := file.Check(); !errors.Is(err, test.want) {
				t.Errorf("Check: got %v, want %v", err, test.want)
			}
			data, err := file.Load()
			if !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
			if err == nil && !bytes.Equal(data, good) {
				t.Errorf("got %q", data)
			}
		})
	}
}

func TestWithoutFiles(t *testing.T) {
	for _, file := range []File{Module(nil), Program(nil)} {
		if err := file.Check(); !errors.Is(err, ErrMissing) {
			t.Errorf("%s: Check: got %v", file.path, err)
		}
		if _, err := file.Load(); !errors.Is(err, ErrMissing) {
			t.Errorf("%s: Load: got %v", file.path, err)
		}
	}
}

// The committed list has every file that cmd/fetch can ask for.
func TestPackedSum(t *testing.T) {
	paths := []string{ModulePath}
	for _, platform := range Platforms {
		goos, goarch, _ := strings.Cut(platform, "/")
		paths = append(paths, ProgramPath(goos, goarch))
	}
	seen := map[[sha256.Size]byte]string{}
	for _, path := range paths {
		sum, err := PackedSum(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
		}
		if other, ok := seen[sum]; ok {
			t.Errorf("%s has the checksum of %s", path, other)
		}
		seen[sum] = path
	}
	if _, err := PackedSum("plan9_386/mediabox.gz"); !errors.Is(err, ErrDamaged) {
		t.Errorf("an unknown file: got %v", err)
	}
}

// scripts/release-files.sh makes the same name in another way.
func TestRelease(t *testing.T) {
	// The SHA-256 of "abc" is an example in its standard.
	if got := release("abc"); got != "built-ba7816bf8f01cfea" {
		t.Errorf("got %s", got)
	}
}
