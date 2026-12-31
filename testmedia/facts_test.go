package testmedia

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jimeh/mediabox"
)

var update = flag.Bool("update", false, "write the facts that were found to the folder facts")

// needs returns how many requests and bytes the facts of a long file may take,
// because its storage can be slow.
func needs(name string) (requests, bytes int64) {
	if name == "sound-goes-on-long.mkv" {
		// Matroska is read from the last key frame to its end, and here that is
		// nearly the whole file.
		return 200, 40 << 20
	}
	if name == "fragments-one-track-ends-early.mp4" || name == "fragments-sound-goes-on.mp4" {
		// The first track ends 3 MB and 1.8 MB before the end of the file, and all
		// fragments behind that are read to find it.
		return 20, 4 << 20
	}
	if name == "long-mp4.mp4" || name == "long-avi.avi" {
		// The index has every picture and every bit of sound, which are 6 MB, and
		// FFmpeg reads all of it.
		return 36, 7 << 20
	}
	return 12, 2 << 20
}

// Both runners find the same, and the generated files have the recorded facts.
func TestFacts(t *testing.T) {
	files := media(t, "small", "files", "long", "public")
	faults := table(t, "faults.txt", 5)
	each(t, files, func(t *testing.T, m medium) {
		found, report := probe(t, m, mediabox.Native)
		again, reportAgain := probe(t, m, mediabox.Wazero)
		if !reflect.DeepEqual(found, again) {
			t.Errorf("the runners differ:\nnative %s\nwazero %s", record(t, found.Facts), record(t, again.Facts))
		}
		if a, b := comparable(report), comparable(reportAgain); !reflect.DeepEqual(a, b) {
			t.Errorf("the reports differ:\nnative %+v\nwazero %+v", a, b)
		}
		t.Logf("%d requests, %d bytes, %v", report.Requests, report.ReadBytes, report.Warnings)
		if m.group == "long" {
			if requests, bytes := needs(m.name); report.Requests > requests || report.ReadBytes > bytes {
				t.Errorf("%d requests and %d bytes are more than %d and %d",
					report.Requests, report.ReadBytes, requests, bytes)
			}
		}
		if m.group != "public" {
			wantRecorded(t, m, record(t, found.Facts))
		}
		us := ours(found)
		for _, row := range faults {
			if row[0] == m.name && us[row[1]] != row[2] {
				t.Errorf("this fault has changed, now it is %q: %s", us[row[1]], strings.Join(row, " | "))
			}
		}
	})
}

const (
	tooManyTags = "The file has too many tags, so some are left out"
	changedTag  = "A tag is too long or not valid UTF-8, so it was changed"
)

func warned(report mediabox.Report, text string) bool {
	return slices.ContainsFunc(report.Warnings, func(w mediabox.Warning) bool { return w.Template == text })
}

func allTags(p *mediabox.Probe) []mediabox.Tag {
	return slices.Concat(p.Tags.File, slices.Concat(p.Tags.Streams...), slices.Concat(p.Tags.Chapters...))
}

// Tags that are more than the output may be are left out, and the facts are not.
func TestLargeTags(t *testing.T) {
	found, report := probe(t, find(t, "files", "tags-large.mkv"), mediabox.Native)
	tags := allTags(found)
	size := 0
	for _, tag := range tags {
		size += 6 * len(tag.Value) // nearly all only have characters that JSON escapes
	}
	if size < 4<<20-64<<10 || size > 4<<20 || report.OutputBytes > 5<<20 {
		t.Errorf("%d tags take %d bytes, and the output has %d", len(tags), size, report.OutputBytes)
	}
	if !warned(report, tooManyTags) {
		t.Errorf("the warning is missing: %+v", report.Warnings)
	}
}

// Tags that are damaged, too long or too many are repaired, cut and left out, and
// the report says so.
func TestDamagedTags(t *testing.T) {
	found, report := probe(t, find(t, "files", "tags-damaged.mkv"), mediabox.Native)
	tags := allTags(found)
	if len(tags) != 4096 {
		t.Errorf("there are %d tags", len(tags))
	}
	for _, tag := range tags {
		if !utf8.ValidString(tag.Key + tag.Value) {
			t.Errorf("a tag is not UTF-8: %.40q", tag)
		}
	}
	for _, want := range []string{tooManyTags, changedTag} {
		if !warned(report, want) {
			t.Errorf("the warning %q is missing: %+v", want, report.Warnings)
		}
	}
}

func wantRecorded(t *testing.T, m medium, found string) {
	path := filepath.Join("facts", strings.TrimSuffix(m.name, filepath.Ext(m.name))+".json")
	if *update {
		if err := os.WriteFile(path, []byte(found), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	recorded, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no facts are recorded, check these and write them with -update:\n%s", found)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(recorded) != found {
		t.Errorf("the facts are not those of %s:\n%s", path, difference(string(recorded), found))
	}
}

// record returns the facts in a form that is easy to read. What is not known is
// left out, and so are bit rates that depend on the build of an encoder: those of
// the file, of video, and of codecs that need more or less for each second.
func record(t testing.TB, facts mediabox.Facts) string {
	t.Helper()
	facts.BitRate = 0
	streams := make([]mediabox.Stream, len(facts.Streams))
	copy(streams, facts.Streams)
	for i := range streams {
		s := &streams[i]
		if s.Index != i {
			t.Errorf("stream %d has the index %d", i, s.Index)
		}
		s.Index = 0 // is left out
		if s.Kind == mediabox.KindVideo || s.Codec == "aac" || s.Codec == "flac" || s.Codec == "truehd" {
			s.BitRate = 0
		}
		if len(s.Dispositions) == 0 {
			s.Dispositions = nil
		}
	}
	facts.Streams = streams
	data, err := json.Marshal(facts, json.OmitZeroStructFields(true), jsontext.WithIndent("  "),
		json.WithMarshalers(json.JoinMarshalers(
			json.MarshalToFunc(func(e *jsontext.Encoder, d time.Duration) error {
				return e.WriteToken(jsontext.String(seconds(d)))
			}),
			json.MarshalToFunc(func(e *jsontext.Encoder, r mediabox.Rational) error {
				return e.WriteToken(jsontext.String(ratio(r)))
			}),
		)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}

func ratio(r mediabox.Rational) string {
	if r.Den == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", r.Num, r.Den)
}

// difference returns the lines that only one of two texts has.
func difference(want, got string) string {
	var b strings.Builder
	only := func(sign string, lines, others string) {
		have := map[string]int{}
		for line := range strings.Lines(others) {
			have[line]++
		}
		for line := range strings.Lines(lines) {
			if have[line]--; have[line] < 0 {
				b.WriteString(sign + line)
			}
		}
	}
	only("- ", want, got)
	only("+ ", got, want)
	return b.String()
}
