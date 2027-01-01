// Package testmedia tests mediabox with real media files, through its public
// API and with both runners.
//
// The variable MEDIABOX_MEDIA is the folder with the files, in the folders
// "files", "long", "hostile", "keys", "segments" and "public". It can also have only the files of
// small.txt, without a folder around them. A test is skipped if it needs a folder
// that is not there, but fails if a file is missing in one that is. Without the
// variable, every test is skipped. scripts/test-media.sh runs the tests in a
// container, so that files that others made are never opened outside of one.
package testmedia

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/experimental"

	"github.com/jimeh/mediabox"
	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
)

// ffprobe is the program that the facts are compared with, see
// ffmpeg.Dockerfile.
const ffprobe = "/ffprobe"

// medium is one file to test.
type medium struct {
	group string // "small", "files", "long", "hostile", "keys", "segments" or "public"
	name  string
	path  string
	size  int64
}

// media returns the files of the groups that are there, in the order of their
// names. It skips the test if there are none, and fails it if one is missing that
// small.txt or public.txt lists.
func media(t testing.TB, groups ...string) []medium {
	t.Helper()
	folder := os.Getenv("MEDIABOX_MEDIA")
	if folder == "" {
		t.Skip("MEDIABOX_MEDIA is not set, run: mise run test:media")
	}
	there := map[string]bool{}
	for _, group := range []string{"files", "long", "hostile", "keys", "segments", "public"} {
		_, err := os.Stat(filepath.Join(folder, group))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		there[group] = err == nil
	}
	all := map[string][]medium{}
	add := func(group, path string) {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() {
			all[group] = append(all[group], medium{group: group, name: filepath.Base(path), path: path, size: info.Size()})
		}
	}
	for _, group := range []string{"files", "long", "hostile", "keys", "segments"} {
		if !there[group] {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(folder, group))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			add(group, filepath.Join(folder, group, entry.Name()))
		}
	}
	for _, row := range table(t, "small.txt", 1) {
		if there["files"] {
			if !slices.ContainsFunc(all["files"], func(m medium) bool { return m.name == row[0] }) {
				t.Fatalf("%s of small.txt is missing", row[0])
			}
		} else if !there["long"] && !there["hostile"] && !there["keys"] && !there["segments"] && !there["public"] {
			add("small", filepath.Join(folder, row[0]))
		}
	}
	if there["public"] {
		// The folder can have others that were in the list once, or that state no
		// license.
		for line := range strings.Lines(read(t, "public.txt")) {
			if row := strings.Fields(line); len(row) == 4 && row[0] != "#" && row[1] != "none" {
				add("public", filepath.Join(folder, "public", row[2]))
			}
		}
	}
	var found []medium
	for _, group := range groups {
		found = append(found, all[group]...)
	}
	if len(found) == 0 {
		t.Skipf("the folder has no files of %s", strings.Join(groups, ", "))
	}
	return found
}

// find returns one file. It skips the test if its group is not there.
func find(t testing.TB, group, name string) medium {
	t.Helper()
	files := media(t, group)
	at := slices.IndexFunc(files, func(m medium) bool { return m.name == name })
	if at < 0 {
		t.Fatalf("%s is missing", name)
	}
	return files[at]
}

func read(t testing.TB, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// each runs a test for every file, as many at once as Go has processors.
func each(t *testing.T, files []medium, test func(*testing.T, medium)) {
	t.Helper()
	for _, m := range files {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			test(t, m)
		})
	}
}

// open returns the file as a source that is closed after the test.
func (m medium) open(t testing.TB) mediabox.Source {
	t.Helper()
	f, err := os.Open(m.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() }) // it was only read
	source := mediabox.FromReaderAt(f, m.size)
	source.Extension = filepath.Ext(m.name)
	return source
}

var backends = []mediabox.Backend{mediabox.Native, mediabox.Wazero}

// shared is an engine that is started by the first test that needs it.
type shared struct {
	once   sync.Once
	engine *mediabox.Engine
	err    error
}

// started has the engines that all tests share, because wazero needs seconds to
// compile the module. They live as long as the test binary.
var started = map[mediabox.Backend]*shared{mediabox.Native: {}, mediabox.Wazero: {}}

func engine(t testing.TB, backend mediabox.Backend) *mediabox.Engine {
	t.Helper()
	files := testbed.BuiltFiles(t)
	s := started[backend]
	s.once.Do(func() {
		ctx := experimental.WithCompilationWorkers(context.Background(), runtime.GOMAXPROCS(0))
		s.engine, s.err = mediabox.New(ctx, mediabox.Config{Files: files, Backend: backend})
	})
	if errors.Is(s.err, embedded.ErrMissing) {
		testbed.Unbuilt(t, "the native program")
	}
	if s.err != nil {
		t.Fatal(s.err, errors.Unwrap(s.err))
	}
	return s.engine
}

// probe returns the facts and tags of a healthy file, read with default limits.
func probe(t testing.TB, m medium, backend mediabox.Backend) (*mediabox.Probe, mediabox.Report) {
	t.Helper()
	result, report, err := engine(t, backend).Probe(t.Context(), m.open(t), mediabox.ProbeOptions{Tags: true})
	if err != nil {
		t.Fatalf("%v: %v, %+v", backend, err, report)
	}
	return result, report
}

// packets returns the packets of a healthy file, or those before the end of one
// that is cut off or damaged. The limits are those of a caller who wants all of a small file.
func packets(t testing.TB, m medium, backend mediabox.Backend) (*mediabox.Packets, mediabox.Report) {
	t.Helper()
	list, report, err := engine(t, backend).Packets(t.Context(), m.open(t), mediabox.PacketOptions{Limits: whole(m)})
	want := damaged[m.name]
	if m.name == "fragments-cut-off.mp4" {
		want = mediabox.ReasonInvalid
	}
	if report.Reason != want || list == nil {
		t.Fatalf("%v: %v, %+v", backend, err, report)
	}
	return list, report
}

func whole(m medium) mediabox.Limits {
	return mediabox.Limits{ReadBytes: 4*m.size + 1<<20, Requests: 10_000, Output: 64 << 20}
}

// comparable returns a report without what differs from run to run.
func comparable(r mediabox.Report) mediabox.Report {
	r.Backend, r.PeakMemory = 0, 0
	r.Total, r.Work, r.Storage, r.Writing = 0, 0, 0, 0
	return r
}

// table reads a file whose lines have columns with " | " between them. Empty
// lines and those that start with "#" are left out. The first two columns are
// different on each line.
func table(t testing.TB, path string, columns int) [][]string {
	t.Helper()
	var rows [][]string
	number := 0
	for line := range strings.Lines(read(t, path)) {
		number++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		row := strings.Split(line, "|")
		if len(row) != columns {
			t.Fatalf("%s:%d has %d columns, not %d", path, number, len(row), columns)
		}
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
		}
		if slices.ContainsFunc(rows, func(other []string) bool { return slices.Equal(other[:min(2, columns)], row[:min(2, columns)]) }) {
			t.Fatalf("%s:%d is there twice", path, number)
		}
		rows = append(rows, row)
	}
	return rows
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.6f", d.Seconds()) }
