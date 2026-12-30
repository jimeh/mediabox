package main

import (
	"bytes"
	"crypto/sha256"
	"go/format"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jimeh/mediabox/internal/embedded"
)

const (
	linux   = "linux_amd64/mediabox.gz"
	mac     = "darwin_arm64/mediabox.gz"
	windows = "windows_amd64/mediabox.exe.gz"
	tag     = "built-0123456789abcdef"
)

// built has the content of the files that the tests use.
var built = map[string]string{
	embedded.ModulePath: "the module", linux: "for Linux", mac: "for macOS", windows: "for Windows",
}

// server notes the path of every request.
type server struct {
	*httptest.Server
	// mu guards requests, because the client asks again after a connection broke,
	// while the first handler can still run.
	mu       sync.Mutex
	requests []string
}

// asked returns the paths since the last call.
func (s *server) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := s.requests
	s.requests = nil
	return requests
}

// newServer starts it. Without a handler, every request fails the test.
func newServer(t *testing.T, handler http.HandlerFunc) *server {
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.URL.Path)
		s.mu.Unlock()
		if handler == nil {
			t.Errorf("the server was asked for %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// newCommand returns a command that writes to an empty folder.
func newCommand(t *testing.T, s *server) command {
	return command{
		folder: t.TempDir(), limit: 100, downloads: s.URL, release: tag,
		sum: func(path string) ([32]byte, error) {
			content, ok := built[path]
			if !ok {
				return [32]byte{}, embedded.ErrDamaged
			}
			return sha256.Sum256([]byte(content)), nil
		},
	}
}

// call runs the command in a package with the name "media".
func call(t *testing.T, c command, arguments ...string) (code int, output string) {
	t.Helper()
	var out bytes.Buffer
	code = c.main(t.Context(), arguments, "media", &out)
	return code, out.String()
}

// content returns every file of a folder.
func content(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(folder), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(filepath.Join(folder, filepath.FromSlash(path)))
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func wantNames(t *testing.T, files map[string]string, want ...string) {
	t.Helper()
	got := slices.Sorted(maps.Keys(files))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the files are %q, want %q", got, want)
	}
	for _, name := range got {
		if text, ok := built[name]; ok && files[name] != text {
			t.Errorf("%s has %q", name, files[name])
		}
	}
}

func put(t *testing.T, folder, path, text string) {
	t.Helper()
	target := filepath.Join(folder, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func says(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { answer(w, text) }
}

// answer ignores that the command can go away before the end.
func answer(w http.ResponseWriter, text string) { _, _ = io.WriteString(w, text) }

// release serves the files.
func release(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	for path, text := range built {
		if assets[path] == name {
			answer(w, text)
			return
		}
	}
	http.NotFound(w, r)
}

// redirect sends every request for a release to a storage, as GitHub does.
func redirect(storage http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, "/"+tag+"/"); ok {
			http.Redirect(w, r, "/storage/"+name+"?key=a-signature", http.StatusFound)
			return
		}
		storage(w, r)
	}
}

func TestDownload(t *testing.T) {
	s := newServer(t, redirect(release))
	c := newCommand(t, s)
	const says = "fetch: the files of release " + tag + " are ready for linux/amd64 (2 downloaded)\n"
	if code, out := call(t, c, "-platforms", "linux/amd64"); code != 0 || out != says {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, c.folder), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go")
	want := []string{
		"/" + tag + "/mediabox.wasm.gz", "/storage/mediabox.wasm.gz",
		"/" + tag + "/mediabox_linux_amd64.gz", "/storage/mediabox_linux_amd64.gz",
	}
	if got := s.asked(); !slices.Equal(got, want) {
		t.Errorf("the requests are %q", got)
	}
}

// A download that fails writes nothing.
func TestDownloadThatFails(t *testing.T) {
	long := strings.Repeat("x", 101)
	for _, test := range []struct {
		name    string
		handler http.HandlerFunc
		want    []string
	}{
		{"no release", http.NotFound, []string{tag, "mediabox.wasm.gz", "-from"}},
		{"a broken server", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "text of the server", http.StatusBadGateway)
		}, []string{"502"}},
		{"another content", says("something else"), []string{"checksum"}},
		{"too large", says(long), []string{"too large"}},
		{"too large without a stated size", func(w http.ResponseWriter, _ *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			answer(w, long)
		}, []string{"too large"}},
		{"a storage that breaks off", redirect(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}), []string{tag, "mediabox.wasm.gz"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newCommand(t, newServer(t, test.handler))
			code, out := call(t, c, "-platforms", "linux/amd64")
			if code != 1 {
				t.Errorf("it ended with %d", code)
			}
			for _, want := range test.want {
				if !strings.Contains(out, want) {
					t.Errorf("%q is not in %q", want, out)
				}
			}
			for _, bad := range []string{"text of the server", "a-signature"} {
				if strings.Contains(out, bad) {
					t.Errorf("%q is in %q", bad, out)
				}
			}
			wantNames(t, content(t, c.folder))
		})
	}
}

// A release without one of the files writes no Go file, and the next run only
// gets what is missing.
func TestIncompleteRelease(t *testing.T) {
	const missing = "mediabox_darwin_arm64.gz"
	complete := false
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !complete && strings.HasSuffix(r.URL.Path, missing) {
			http.NotFound(w, r)
			return
		}
		release(w, r)
	})
	c := newCommand(t, s)
	code, out := call(t, c, "-platforms", "linux/amd64,darwin/arm64")
	if code != 1 || !strings.Contains(out, missing) {
		t.Errorf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, c.folder), embedded.ModulePath, linux)

	complete = true
	s.asked()
	if code, out := call(t, c, "-platforms", "linux/amd64,darwin/arm64"); code != 0 {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	if got, want := s.asked(), []string{"/" + tag + "/" + missing}; !slices.Equal(got, want) {
		t.Errorf("the requests are %q", got)
	}
}

func TestRunAgain(t *testing.T) {
	s := newServer(t, release)
	c := newCommand(t, s)
	run := func(platforms, says string) map[string]string {
		t.Helper()
		if code, out := call(t, c, "-platforms", platforms); code != 0 || !strings.Contains(out, says) {
			t.Fatalf("it ended with %d: %s", code, out)
		}
		return content(t, c.folder)
	}
	first := run("linux/amd64,windows/amd64", "linux/amd64, windows/amd64 (3 downloaded)")
	wantNames(t, first, embedded.ModulePath, linux, windows,
		"files_linux_amd64.go", "files_windows_amd64.go", "files_other.go")

	put(t, c.folder, linux, "damaged")
	s.asked()
	if again := run("linux/amd64,windows/amd64", "(1 downloaded)"); !maps.Equal(again, first) {
		t.Errorf("the files are now %q", again)
	}
	if got, want := s.asked(), []string{"/" + tag + "/mediabox_linux_amd64.gz"}; !slices.Equal(got, want) {
		t.Errorf("the requests are %q", got)
	}

	// Everything is there, so nothing asks the server any more.
	s.Close()
	if again := run("windows/amd64,linux/amd64", "(already there)"); !maps.Equal(again, first) {
		t.Errorf("the files are now %q", again)
	}
	put(t, c.folder, "windows_amd64/notes.txt", "of somebody else")
	put(t, c.folder, "files_plan9_386.go", "of somebody else")
	wantNames(t, run("linux/amd64", "for linux/amd64 (already there)"), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go",
		"windows_amd64/notes.txt", "files_plan9_386.go")
	s = newServer(t, release)
	c.downloads = s.URL
	run("darwin/arm64", "(1 downloaded)")
	if _, err := os.Stat(filepath.Join(c.folder, "linux_amd64")); !os.IsNotExist(err) {
		t.Errorf("the empty folder is still there: %v", err)
	}
}

// Nothing is written or removed if one of the names belongs to somebody else.
func TestForeignGoFile(t *testing.T) {
	for _, name := range []string{"files_linux_amd64.go", "files_windows_arm64.go", "files_other.go"} {
		t.Run(name, func(t *testing.T) {
			c := newCommand(t, newServer(t, nil))
			put(t, c.folder, name, "package media\n")
			put(t, c.folder, windows, "old")
			before := content(t, c.folder)
			code, out := call(t, c, "-platforms", "linux/amd64")
			if code != 1 || !strings.Contains(out, name) {
				t.Errorf("it ended with %d: %s", code, out)
			}
			if after := content(t, c.folder); !maps.Equal(after, before) {
				t.Errorf("the files are now %q", after)
			}
		})
	}
}

// symlink makes a link. Windows only lets some users do that.
func symlink(t *testing.T, to, name string) {
	t.Helper()
	if err := os.Symlink(to, name); err != nil && runtime.GOOS == "windows" {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
}

// A link could lead to files of somebody else, and Go does not embed one. Nothing
// is written or removed if there is one, or anything else that does not belong
// there, also for a platform that is not wanted.
func TestNoPlainFile(t *testing.T) {
	const good, dangling, file, folder = "a good link", "a dangling link", "a file", "a folder"
	for _, test := range []struct{ kind, name string }{
		{good, "module"},
		{good, "linux_amd64"},
		{good, "windows_amd64"},
		{good, embedded.ModulePath},
		{good, linux},
		{good, windows},
		{good, "files_linux_amd64.go"},
		{good, "files_windows_amd64.go"},
		{good, "files_other.go"},
		{dangling, "windows_amd64"},
		{dangling, "files_other.go"},
		{file, "module"},
		{folder, windows},
		{folder, "files_other.go"},
	} {
		t.Run(test.kind+" "+test.name, func(t *testing.T) {
			elsewhere := t.TempDir()
			for path, text := range built {
				put(t, elsewhere, path, text)
			}
			for _, name := range []string{"files_linux_amd64.go", "files_windows_amd64.go", "files_other.go"} {
				put(t, elsewhere, name, header+"\n")
			}
			before := content(t, elsewhere)

			s := newServer(t, release)
			c := newCommand(t, s)
			target := filepath.Join(c.folder, filepath.FromSlash(test.name))
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			switch test.kind {
			case good:
				symlink(t, filepath.Join(elsewhere, filepath.FromSlash(test.name)), target)
			case dangling:
				symlink(t, filepath.Join(elsewhere, "missing"), target)
			case file:
				put(t, c.folder, test.name, "")
			case folder:
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			old, err := os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}

			code, out := call(t, c, "-platforms", "linux/amd64")
			if code != 1 || !strings.Contains(out, test.name+" is not") || !strings.Contains(out, "nothing was changed") {
				t.Errorf("it ended with %d: %s", code, out)
			}
			if got := s.asked(); len(got) != 0 {
				t.Errorf("the requests are %q", got)
			}
			if after := content(t, elsewhere); !maps.Equal(after, before) {
				t.Errorf("the other folder now has %q", after)
			}
			if now, err := os.Lstat(target); err != nil || now.Mode() != old.Mode() {
				t.Errorf("%s has changed: %v", test.name, err)
			}
			if entries, err := os.ReadDir(c.folder); err != nil || len(entries) != 1 {
				t.Errorf("the folder has %v, %v", entries, err)
			}
		})
	}
}

// The folder that the command runs in may be reached through a link.
func TestLinkedFolder(t *testing.T) {
	c := newCommand(t, newServer(t, release))
	target := c.folder
	c.folder = filepath.Join(t.TempDir(), "link")
	symlink(t, target, c.folder)
	if code, out := call(t, c, "-platforms", "linux/amd64"); code != 0 {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, target), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go")
}

func TestFrom(t *testing.T) {
	from := t.TempDir()
	for path, text := range built {
		put(t, from, path, text)
	}
	c := newCommand(t, newServer(t, nil))
	if code, out := call(t, c, "-from", from, "-platforms", "darwin/arm64"); code != 0 ||
		!strings.Contains(out, "(2 copied from "+from+")") {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, c.folder), embedded.ModulePath, mac, "files_darwin_arm64.go", "files_other.go")

	for name, text := range map[string]string{
		"missing": "", "another content": "something else", "too large": strings.Repeat("x", 101),
	} {
		t.Run(name, func(t *testing.T) {
			from := t.TempDir()
			if text != "" {
				put(t, from, embedded.ModulePath, text)
			}
			c := newCommand(t, newServer(t, nil))
			if code, out := call(t, c, "-from", from); code != 1 {
				t.Errorf("it ended with %d: %s", code, out)
			}
			wantNames(t, content(t, c.folder))
		})
	}
}

func TestUsage(t *testing.T) {
	for _, test := range []struct {
		name      string
		arguments []string
		code      int
		text      string
	}{
		{"help", []string{"-h"}, 0, "-platforms"},
		{"an unknown platform", []string{"-platforms", "linux/amd64,plan9/386"}, 2, `"plan9/386"`},
		{"no platform", []string{"-platforms", ""}, 2, "no platform"},
		{"an empty platform", []string{"-platforms", "linux/amd64,"}, 2, `""`},
		{"another argument", []string{"linux/amd64"}, 2, "linux/amd64"},
		{"an unknown flag", []string{"-to", "x"}, 2, "-to"},
		// What go generate makes of a variable that is not set.
		{"an empty folder", []string{"-from", ""}, 2, "-from"},
		{"no package", []string{"-package", ""}, 2, "-package"},
		{"a keyword as the package", []string{"-package", "func"}, 2, `"func"`},
		{"more than a name", []string{"-package", "media\nvar x int"}, 2, "cannot be"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := newCommand(t, newServer(t, nil))
			if code, out := call(t, c, test.arguments...); code != test.code || !strings.Contains(out, test.text) {
				t.Errorf("it ended with %d: %s", code, out)
			}
			wantNames(t, content(t, c.folder))
		})
	}
}

func TestGoFiles(t *testing.T) {
	const program = `// Code generated by github.com/jimeh/mediabox/cmd/fetch. DO NOT EDIT.

package other

import "embed"

// Files is for mediabox.Config.Files. It has the module, and the native program for windows/amd64.
//
//go:embed module/mediabox.wasm.gz windows_amd64/mediabox.exe.gz
var Files embed.FS
`
	const others = `// Code generated by github.com/jimeh/mediabox/cmd/fetch. DO NOT EDIT.

//go:build !(darwin && arm64) && !(windows && amd64)

package other

import "embed"

// Files is for mediabox.Config.Files. It has only the module, which wazero runs.
//
//go:embed module/mediabox.wasm.gz
var Files embed.FS
`
	c := newCommand(t, newServer(t, release))
	if code, out := call(t, c, "-package", "other", "-platforms", "windows/amd64,darwin/arm64"); code != 0 {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	files := content(t, c.folder)
	for name, want := range map[string]string{"files_windows_amd64.go": program, "files_other.go": others} {
		if files[name] != want {
			t.Errorf("%s is\n%s", name, files[name])
		}
		if formatted, err := format.Source([]byte(files[name])); err != nil || string(formatted) != files[name] {
			t.Errorf("%s is not formatted: %v\n%s", name, err, formatted)
		}
	}
}

// The list has the module and one program for each platform, and nothing twice.
func TestAssets(t *testing.T) {
	want := []string{embedded.ModulePath}
	for _, platform := range embedded.Platforms {
		want = append(want, programPath(platform))
	}
	var paths, names []string
	for line := range strings.Lines(assetList) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), " ")
		if len(fields) != 2 || fields[1] == "" || strings.Contains(fields[1], "/") {
			t.Fatalf("the line %q is not a path and a name", line)
		}
		if slices.Contains(names, fields[1]) {
			t.Errorf("the name %s is there twice", fields[1])
		}
		paths, names = append(paths, fields[0]), append(names, fields[1])
	}
	slices.Sort(want)
	slices.Sort(paths)
	if !slices.Equal(paths, want) {
		t.Errorf("the paths are %q, want %q", paths, want)
	}
}
