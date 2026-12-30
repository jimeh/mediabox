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
	"testing"

	"github.com/jimeh/mediabox/internal/embedded"
)

const (
	linux   = "linux_amd64/mediabox.gz"
	mac     = "darwin_arm64/mediabox.gz"
	windows = "windows_amd64/mediabox.exe.gz"
	tag     = "built-0123456789abcdef"
	secret  = "a-token"
)

// built has the content of the files that the tests use.
var built = map[string]string{
	embedded.ModulePath: "the module", linux: "for Linux", mac: "for macOS", windows: "for Windows",
}

// hub is a GitHub with three hosts, which notes every request to them.
type hub struct {
	web, api, storage *httptest.Server
	requests          []string // the host, the path, and the token
}

// newHub starts it. A handler that is nil fails the test.
func newHub(t *testing.T, web, api, storage http.HandlerFunc) *hub {
	h := &hub{}
	serve := func(name string, handler http.HandlerFunc) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.requests = append(h.requests, strings.TrimSpace(name+" "+r.URL.Path+" "+r.Header.Get("Authorization")))
			if handler == nil {
				t.Errorf("%s was asked for %s", name, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			handler(w, r)
		}))
		t.Cleanup(server.Close)
		return server
	}
	h.web, h.api, h.storage = serve("web", web), serve("api", api), serve("storage", storage)
	return h
}

// newCommand returns a command that writes to an empty folder.
func newCommand(t *testing.T, h *hub) command {
	return command{
		folder: t.TempDir(), limit: 100, github: github{web: h.web.URL, api: h.api.URL, release: tag},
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
func call(t *testing.T, c command, env map[string]string, arguments ...string) (code int, output string) {
	t.Helper()
	all := map[string]string{"GOPACKAGE": "media"}
	maps.Copy(all, env)
	var out bytes.Buffer
	code = c.main(t.Context(), arguments, func(name string) string { return all[name] }, &out)
	if strings.Contains(out.String(), secret) {
		t.Errorf("the output has the token: %s", out.String())
	}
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

const (
	direct  = "/jimeh/mediabox/releases/download/" + tag + "/"
	listing = "/repos/jimeh/mediabox/releases/tags/" + tag
	asset   = "/repos/jimeh/mediabox/releases/assets/"
)

// release serves the files, whether they are asked for directly or after a redirect.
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

// private is an API that lists two files, and redirects to the storage for them.
func private(storage func() string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer "+secret:
			http.NotFound(w, r)
		case r.URL.Path == listing:
			// The addresses are wrong, because nothing may use them.
			answer(w, `{"id":1,"assets":[
				{"id":7,"name":"mediabox.wasm.gz","url":"http://127.0.0.1:1/","browser_download_url":"http://127.0.0.1:1/"},
				{"id":8,"name":"mediabox_linux_amd64.gz","url":"http://127.0.0.1:1/"}]}`)
		case r.Header.Get("Accept") != "application/octet-stream":
			http.Error(w, "this is not how to get an asset", http.StatusBadRequest)
		case r.URL.Path == asset+"7":
			http.Redirect(w, r, storage()+"/mediabox.wasm.gz?key=a-signature", http.StatusFound)
		case r.URL.Path == asset+"8":
			http.Redirect(w, r, storage()+"/mediabox_linux_amd64.gz?key=a-signature", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}
}

func TestDownload(t *testing.T) {
	both := []string{direct + "mediabox.wasm.gz", direct + "mediabox_linux_amd64.gz"}
	viaAPI := []string{
		"web " + both[0], "api " + listing + " Bearer " + secret, "api " + asset + "7 Bearer " + secret, "storage /mediabox.wasm.gz",
		"web " + both[1], "api " + asset + "8 Bearer " + secret, "storage /mediabox_linux_amd64.gz",
	}
	for _, test := range []struct {
		name     string
		env      map[string]string
		web      http.HandlerFunc
		requests []string
	}{
		{"public", map[string]string{"GH_TOKEN": secret}, release, []string{"web " + both[0], "web " + both[1]}},
		{"private", map[string]string{"GH_TOKEN": secret, "GITHUB_TOKEN": "another"}, http.NotFound, viaAPI},
		{"private with the other variable", map[string]string{"GITHUB_TOKEN": secret}, http.NotFound, viaAPI},
	} {
		t.Run(test.name, func(t *testing.T) {
			var h *hub
			h = newHub(t, test.web, private(func() string { return h.storage.URL }), release)
			c := newCommand(t, h)
			const says = "fetch: the files of release " + tag + " are ready for linux/amd64 (2 downloaded)\n"
			if code, out := call(t, c, test.env, "-platforms", "linux/amd64"); code != 0 || out != says {
				t.Fatalf("it ended with %d: %s", code, out)
			}
			wantNames(t, content(t, c.folder), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go")
			if !slices.Equal(h.requests, test.requests) {
				t.Errorf("the requests are\n%s", strings.Join(h.requests, "\n"))
			}
		})
	}
}

// A download that fails writes nothing.
func TestDownloadThatFails(t *testing.T) {
	token := map[string]string{"GH_TOKEN": secret}
	long := strings.Repeat("x", 101)
	for _, test := range []struct {
		name              string
		env               map[string]string
		web, api, storage http.HandlerFunc // the API is private if this is nil
		want              []string
	}{
		{"no release and no token", nil, http.NotFound, nil, nil, []string{tag, "GH_TOKEN", "-from"}},
		{"no release for the token", token, http.NotFound, http.NotFound, nil, []string{tag, "GH_TOKEN", "-from"}},
		{"a broken server", token, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "text of the server", http.StatusBadGateway)
		}, nil, nil, []string{"502"}},
		{"another content", nil, says("something else"), nil, nil, []string{"checksum"}},
		{"too large", nil, says(long), nil, nil, []string{"too large"}},
		{"too large without a stated size", nil, func(w http.ResponseWriter, _ *http.Request) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			answer(w, long)
		}, nil, nil, []string{"too large"}},
		{"too large a listing", token, http.NotFound, says(strings.Repeat(" ", maxListing+1)), nil, []string{"too large"}},
		{"a listing that is not valid", token, http.NotFound, says("[]"), nil, []string{"not valid"}},
		{"a storage that breaks off", token, http.NotFound, nil, func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}, []string{"mediabox.wasm.gz"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var h *hub
			if test.api == nil && test.storage != nil {
				test.api = private(func() string { return h.storage.URL })
			}
			h = newHub(t, test.web, test.api, test.storage)
			c := newCommand(t, h)
			code, out := call(t, c, test.env, "-platforms", "linux/amd64")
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
	var h *hub
	h = newHub(t, http.NotFound, private(func() string { return h.storage.URL }), release)
	c := newCommand(t, h)
	env := map[string]string{"GH_TOKEN": secret}
	code, out := call(t, c, env, "-platforms", "linux/amd64,darwin/arm64")
	if code != 1 || !strings.Contains(out, "mediabox_darwin_arm64.gz") {
		t.Errorf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, c.folder), embedded.ModulePath, linux)

	next := newHub(t, release, nil, nil)
	c.github.web, c.github.api = next.web.URL, next.api.URL
	if code, out := call(t, c, nil, "-platforms", "linux/amd64,darwin/arm64"); code != 0 {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	if want := []string{"web " + direct + "mediabox_darwin_arm64.gz"}; !slices.Equal(next.requests, want) {
		t.Errorf("the requests are %q", next.requests)
	}
}

func TestRunAgain(t *testing.T) {
	h := newHub(t, release, nil, nil)
	c := newCommand(t, h)
	run := func(platforms, says string) map[string]string {
		t.Helper()
		if code, out := call(t, c, nil, "-platforms", platforms); code != 0 || !strings.Contains(out, says) {
			t.Fatalf("it ended with %d: %s", code, out)
		}
		return content(t, c.folder)
	}
	first := run("linux/amd64,windows/amd64", "linux/amd64, windows/amd64 (3 downloaded)")
	wantNames(t, first, embedded.ModulePath, linux, windows,
		"files_linux_amd64.go", "files_windows_amd64.go", "files_other.go")

	put(t, c.folder, linux, "damaged")
	h.requests = nil
	if again := run("linux/amd64,windows/amd64", "(1 downloaded)"); !maps.Equal(again, first) {
		t.Errorf("the files are now %q", again)
	}
	if want := []string{"web " + direct + "mediabox_linux_amd64.gz"}; !slices.Equal(h.requests, want) {
		t.Errorf("the requests are %q", h.requests)
	}

	// Everything is there, so nothing asks the server any more.
	h.web.Close()
	if again := run("windows/amd64,linux/amd64", "(already there)"); !maps.Equal(again, first) {
		t.Errorf("the files are now %q", again)
	}
	put(t, c.folder, "windows_amd64/notes.txt", "of somebody else")
	put(t, c.folder, "files_plan9_386.go", "of somebody else")
	wantNames(t, run("linux/amd64", "for linux/amd64 (already there)"), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go",
		"windows_amd64/notes.txt", "files_plan9_386.go")
	h = newHub(t, release, nil, nil)
	c.github.web = h.web.URL
	run("darwin/arm64", "(1 downloaded)")
	if _, err := os.Stat(filepath.Join(c.folder, "linux_amd64")); !os.IsNotExist(err) {
		t.Errorf("the empty folder is still there: %v", err)
	}
}

// Nothing is written or removed if one of the names belongs to somebody else.
func TestForeignGoFile(t *testing.T) {
	for _, name := range []string{"files_linux_amd64.go", "files_windows_arm64.go", "files_other.go"} {
		t.Run(name, func(t *testing.T) {
			c := newCommand(t, newHub(t, nil, nil, nil))
			put(t, c.folder, name, "package media\n")
			put(t, c.folder, windows, "old")
			before := content(t, c.folder)
			code, out := call(t, c, nil, "-platforms", "linux/amd64")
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

			h := newHub(t, release, nil, nil)
			c := newCommand(t, h)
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

			code, out := call(t, c, nil, "-platforms", "linux/amd64")
			if code != 1 || !strings.Contains(out, test.name+" is not") || !strings.Contains(out, "nothing was changed") {
				t.Errorf("it ended with %d: %s", code, out)
			}
			if len(h.requests) != 0 {
				t.Errorf("the requests are %q", h.requests)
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
	c := newCommand(t, newHub(t, release, nil, nil))
	target := c.folder
	c.folder = filepath.Join(t.TempDir(), "link")
	symlink(t, target, c.folder)
	if code, out := call(t, c, nil, "-platforms", "linux/amd64"); code != 0 {
		t.Fatalf("it ended with %d: %s", code, out)
	}
	wantNames(t, content(t, target), embedded.ModulePath, linux, "files_linux_amd64.go", "files_other.go")
}

func TestFrom(t *testing.T) {
	from := t.TempDir()
	for path, text := range built {
		put(t, from, path, text)
	}
	c := newCommand(t, newHub(t, nil, nil, nil))
	if code, out := call(t, c, nil, "-from", from, "-platforms", "darwin/arm64"); code != 0 ||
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
			c := newCommand(t, newHub(t, nil, nil, nil))
			if code, out := call(t, c, nil, "-from", from); code != 1 {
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
			c := newCommand(t, newHub(t, nil, nil, nil))
			if code, out := call(t, c, nil, test.arguments...); code != test.code || !strings.Contains(out, test.text) {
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
	c := newCommand(t, newHub(t, release, nil, nil))
	if code, out := call(t, c, nil, "-package", "other", "-platforms", "windows/amd64,darwin/arm64"); code != 0 {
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
