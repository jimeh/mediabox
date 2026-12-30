package embedded

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"testing/fstest"
)

func TestLoad(t *testing.T) {
	const name = "module/mediabox.wasm"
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
	sums := line([]byte("another file"), "linux_amd64/mediabox") + line(packed.Data, name+".gz") + line(good, name)

	for _, test := range []struct {
		name string
		file *fstest.MapFile
		sums string
		want error
	}{
		{"a good file", packed, sums, nil},
		{"longer paths in the list", packed, line(packed.Data, long+".gz") + line(good, long), nil},
		{"only a placeholder", nil, sums, ErrMissing},
		{"another content", pack([]byte("other")), sums, ErrDamaged},
		{"cut off", cut, sums, ErrDamaged},
		{"not compressed", &fstest.MapFile{Data: good}, sums, ErrDamaged},
		{"no checksum", packed, "", ErrDamaged},
		{"half a checksum", packed, "abcd  " + name + "\nabcd  " + name + ".gz\n", ErrDamaged},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := fstest.MapFS{"files/module/placeholder.txt": {}}
			if test.file != nil {
				files["files/"+name+".gz"] = test.file
			}
			file := File{files: files, sums: test.sums, name: name}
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
