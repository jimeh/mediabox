package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"unicode"
	"unicode/utf8"

	"github.com/jimeh/mediabox"
	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

func TestMain(m *testing.M) { testbed.Main(m) }

var update = flag.Bool("update", false, "write what the command prints to testdata")

// newCommand returns the command as it is without built files. Windows cannot
// remove an open file, so this closes what the command leaves open.
func newCommand(t *testing.T) command {
	files, err := fs.Sub(built, "files")
	if err != nil {
		t.Fatal(err)
	}
	return command{
		version: "1.2.3", files: files,
		open: func(name string) (io.ReaderAt, int64, error) {
			file, size, err := open(name)
			if closer, ok := file.(io.Closer); ok {
				t.Cleanup(func() {
					if err := closer.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			return file, size, err
		},
	}
}

// outcome is what one call printed.
type outcome struct {
	code          int
	out, messages string
}

// call runs the command, and fails the test if anything that it prints could
// change a terminal.
func call(t *testing.T, c command, arguments ...string) outcome {
	t.Helper()
	return callWith(t, c, t.Context(), arguments...)
}

func callWith(t *testing.T, c command, ctx context.Context, arguments ...string) outcome {
	t.Helper()
	var out, messages bytes.Buffer
	code := c.main(ctx, arguments, &out, &messages)
	for name, text := range map[string]string{"output": out.String(), "messages": messages.String()} {
		bad := func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) }
		if !utf8.ValidString(text) || strings.ContainsFunc(text, bad) {
			t.Errorf("the %s have characters that are not printable: %q", name, text)
		}
	}
	return outcome{code, out.String(), messages.String()}
}

// want fails the test unless the call ended with the code, and one line of its
// messages has the text.
func (o outcome) want(t *testing.T, code int, message string) {
	t.Helper()
	if o.code != code || !strings.Contains(o.messages, message) || message == "" && o.messages != "" {
		t.Errorf("it ended with %d and %q, want %d and %q", o.code, o.messages, code, message)
	}
}

// packet is one line of the list, which the command writes without a type.
type packet struct {
	Stream   int      `json:"stream"`
	PTS      *int64   `json:"pts"`
	DTS      *int64   `json:"dts"`
	Duration *int64   `json:"duration"`
	Position *int64   `json:"position"`
	Size     int64    `json:"size_bytes"`
	Flags    []string `json:"flags"`
}

// parsed is the JSON of both commands.
type parsed struct {
	SchemaVersion int             `json:"schema_version"`
	Error         *failure        `json:"error"`
	Facts         *facts          `json:"facts"`
	Tags          *tags           `json:"tags"`
	Streams       *[]packetStream `json:"streams"`
	Packets       *[]packet       `json:"packets"`
	Report        *report         `json:"report"`
}

// parse reads the output, which has to be exactly one document.
func (o outcome) parse(t *testing.T) parsed {
	t.Helper()
	var p parsed
	if err := json.Unmarshal([]byte(o.out), &p); err != nil || p.SchemaVersion != schemaVersion {
		t.Fatalf("this is not a document: %v\n%s", err, o.out)
	}
	return p
}

// reason returns the reason of the error, or nothing.
func (p parsed) reason() string {
	if p.Error == nil {
		return ""
	}
	return p.Error.Reason
}

// put writes a file and returns its path.
func put(t *testing.T, name string, content []byte) string {
	t.Helper()
	name = filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(name, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// golden compares a text with a file in testdata.
func golden(t *testing.T, name, got string) {
	t.Helper()
	// The times differ, and the checksum is that of the test module.
	got = regexp.MustCompile(`((?:work|total)_seconds": ?)[0-9.e-]+`).ReplaceAllString(got, `${1}0`)
	got = regexp.MustCompile(`(module_sha256": ?)"[0-9a-f]{64}"`).ReplaceAllString(got, `${1}"checksum"`)
	if *update {
		if err := os.WriteFile(filepath.Join("testdata", name), []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s is different, run the test with -update and look at the change. Got:\n%s", name, got)
	}
}

// hostile is text that tries to change the terminal. The JSON records escape the
// same runes in another way.
const hostile = "a\x1b[2J\x07\r\n\t\x7f\u009b31m\u202egpj.\u2066\u200b\u2028\U000e0041 \u00e9\u65e5\U0001f600\"\\"

// full is a result with a value for everything.
func full(t *testing.T) testbed.Script {
	t.Helper()
	text, err := json.Marshal(hostile)
	if err != nil {
		t.Fatal(err)
	}
	return testbed.Script(nil).
		Record(wire.RecordFile, `{"format":"matroska,webm","start_us":1500000,"duration_us":20021001,"duration_from":"estimate",`+
			`"bit_rate":4322500,"read_to_end":true,"streams":4,"chapters":2}`).
		Record(wire.RecordStream, `{"index":0,"kind":"video","codec":"hevc","profile":"Main 10","level":150,"time_base":[1,90000],`+
			`"start_us":1500000,"duration_us":20000000,"end_us":20021001,"bit_rate":4000000,"dispositions":["default","forced"],"language":"eng",`+
			`"video":{"width":3840,"height":2160,"sar":[1,1],"frame_rate":[24000,1001],"pixel_format":"yuv420p10le","depth":10,`+
			`"field_order":"tb","rotation":90,"range":"tv","primaries":"bt2020","transfer":"smpte2084","matrix":"bt2020nc",`+
			`"mastering":{"primaries":[[34000,50000],[16000,50000],[13250,50000],[34500,50000],[7500,50000],[3000,50000]],`+
			`"white":[[15635,50000],[16450,50000]],"min":[50,10000],"max":[10000000,10000]},`+
			`"light":{"max_cll":1000,"max_fall":400},"hdr10_plus":true,`+
			`"dolby_vision":{"profile":8,"level":6,"compatibility":1,"rpu":true,"el":false,"bl":true},"key_frame":true}}`).
		Record(wire.RecordStream, `{"index":1,"kind":"audio","codec":"flac","time_base":[1,48000],"start_us":1479000,"bit_rate":900,`+
			`"language":"deu","audio":{"sample_rate":44100,"channels":6,"layout":"5.1(side)","depth":24}}`).
		Record(wire.RecordStream, `{"index":2,"kind":"video","codec":"mjpeg","dispositions":["attached_pic"],`+
			`"video":{"width":600,"height":600,"frame_rate":[90000,1]}}`).
		Record(wire.RecordStream, `{"index":3,"kind":"subtitle","codec":"subrip"}`).
		Record(wire.RecordChapter, `{"index":0,"start_us":0,"end_us":8000000}`).
		Record(wire.RecordChapter, `{"index":1,"start_us":8000000}`).
		Record(wire.RecordFileTags, `{"tags":[["title","Low Tide"],["artist","one"],["artist","two"]]}`).
		Record(wire.RecordStreamTags, `{"index":1,"tags":[[`+string(text)+`,`+string(text)+`],["long","`+strings.Repeat("\u00e9", maxText+1)+`"]]}`).
		Record(wire.RecordChapterTags, `{"index":0,"tags":[["TITLE",`+string(text)+`]]}`).
		Warn(24, "matroska,webm", "Unknown entry 0x%X\n").
		Warn(24, "matroska,webm", "Unknown entry 0x%X\n").
		Warn(16, "", "Something else")
}

// empty is a result with nothing that is known.
var empty = testbed.Script(nil).
	Record(wire.RecordFile, `{"format":"avi","streams":3,"chapters":1}`).
	Record(wire.RecordStream, `{"index":0,"kind":"video","video":{"mastering":{},"light":{}}}`).
	Record(wire.RecordStream, `{"index":1,"kind":"audio"}`).
	Record(wire.RecordStream, `{"index":2,"kind":"unknown"}`).
	Record(wire.RecordChapter, `{"index":0}`)

// listed is a list of two packets. The first has a value for everything, and the
// second nothing that is known. The stream 0 has none.
func listed() testbed.Script {
	base := binary.LittleEndian.AppendUint32(nil, 1)
	base = binary.LittleEndian.AppendUint32(base, 1)
	base = binary.LittleEndian.AppendUint32(base, 90000)
	unknown := int64(mediabox.UnknownTicks)
	return testbed.Script(nil).
		Record(wire.RecordTimeBase, string(base)).
		Record(wire.RecordPackets, packetRecord(23, 1<<62+1, -1, 3003, 4096, 777)+
			packetRecord(0, unknown, unknown, unknown, -1, 0))
}

// packetRecord returns a packet of stream 1.
func packetRecord(flags uint32, pts, dts, duration, position int64, size uint32) string {
	b := binary.LittleEndian.AppendUint32(nil, 1)
	b = binary.LittleEndian.AppendUint32(b, flags)
	for _, n := range []int64{pts, dts, duration, position} {
		b = binary.LittleEndian.AppendUint64(b, uint64(n))
	}
	b = binary.LittleEndian.AppendUint32(b, size)
	return string(binary.LittleEndian.AppendUint32(b, 0))
}

func TestGolden(t *testing.T) {
	program := testbed.Program(t, "script")
	for _, test := range []struct {
		name      string
		script    testbed.Script
		arguments []string
		code      int
		message   string
	}{
		{"full.json", full(t), []string{"probe", "--json", "--tags"}, 0, ""},
		{"full.txt", full(t), []string{"probe", "--tags"}, 0, ""},
		{"no-tags.txt", full(t), []string{"probe"}, 0, ""},
		{"empty.json", empty, []string{"probe", "--json"}, 0, ""},
		{"empty.txt", empty, []string{"probe"}, 0, ""},
		{"packets.json", listed(), []string{"packets", "--json"}, 0, ""},
		{"no-packets.json", nil, []string{"packets", "--json"}, 0, ""},
		{"packets-damaged.json", listed().Code(-1094995529), []string{"packets", "--json"}, 1, "the file is damaged"},
		{"packets-failed.json", listed().Code(-5), []string{"packets", "--json"}, 1, "FFmpeg failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := test.script
			if test.arguments[0] == probe && !strings.Contains(strings.Join(test.arguments, " "), "--tags") {
				script = withoutTags(script)
			}
			arguments := append(test.arguments, "--program", program, put(t, "media.mkv", script))
			got := call(t, newCommand(t), arguments...)
			got.want(t, test.code, test.message)
			if strings.HasSuffix(test.name, ".json") {
				got.parse(t)
			}
			golden(t, test.name, got.out)
		})
	}
}

// The number of streams that are missing is in the JSON.
func TestStreamsLeftOut(t *testing.T) {
	script := testbed.Script(nil).Record(wire.RecordFile, `{"format":"avi","streams":256,"streams_left_out":44}`)
	for i := range 256 {
		script = script.Record(wire.RecordStream, fmt.Sprintf(`{"index":%d,"kind":"data"}`, i))
	}
	got := call(t, newCommand(t), "probe", "--json", "--program", testbed.Program(t, "script"), put(t, "a.mkv", script))
	got.want(t, 0, "")
	if facts := got.parse(t).Facts; len(facts.Streams) != 256 || facts.StreamsLeftOut != 44 {
		t.Errorf("got %d streams, and %d left out", len(facts.Streams), facts.StreamsLeftOut)
	}
}

// withoutTags removes the records with tags, which the library refuses if nobody
// asked for them.
func withoutTags(script testbed.Script) testbed.Script {
	var kept testbed.Script
	for len(script) > 0 {
		size := 6 + int(binary.LittleEndian.Uint32(script[2:]))
		kind := wire.RecordKind(script[1])
		if script[0] != 'o' || kind < wire.RecordFileTags || kind > wire.RecordChapterTags {
			kept = append(kept, script[:size]...)
		}
		script = script[size:]
	}
	return kept
}

// The escapes do not change the text.
func TestHostileTags(t *testing.T) {
	got := call(t, newCommand(t), "probe", "--json", "--tags", "--program", testbed.Program(t, "script"), put(t, "a.mkv", full(t)))
	got.want(t, 0, "")
	document := got.parse(t)
	if first := document.Tags.Streams[1][0]; first.Key != hostile || first.Value != hostile {
		t.Errorf("the tag is now %q", first)
	}
}

func TestHostileArguments(t *testing.T) {
	c := newCommand(t)
	bad := "x" + hostile + "\xff"
	for _, arguments := range [][]string{
		{bad},
		{"--version", bad},
		{"probe", "--" + bad, "file"},
		{"probe", "--json=" + bad, "file"},
		{"probe", "---json=" + bad, "file"},
		{"probe", "--limit", bad, "file"},
		{"probe", "--limit", "bytes=" + bad, "file"},
		{"probe", "--limit", "work=" + bad, "file"},
		{"probe", "--backend", bad, "file"},
		{"probe", "one", bad},
	} {
		if got := call(t, c, arguments...); got.code != 2 || got.out != "" || got.messages == "" {
			t.Errorf("%q ended with %+v", arguments, got)
		}
	}
	// Here the text is the path.
	got := call(t, c, "probe", "--json", bad)
	got.want(t, 1, `a\x1b[2J\a\r\n`)
	if document := got.parse(t); document.reason() != reasonOpen || strings.Contains(document.Error.Message, "gpj") {
		t.Errorf("the error is %+v", document.Error)
	}
}

// Unicode calls these printable, but nobody can see them. The list does not come from
// the tables that the command uses.
func TestInvisible(t *testing.T) {
	for _, r := range []rune{0x34f, 0x115f, 0x17b4, 0x180b, 0x3164, 0xfe0f, 0xffa0, 0xe0101} {
		text := "a" + string(r) + "\u00e9"
		if got := clean(text); strings.ContainsRune(got, r) || !strings.HasPrefix(got, `"a\`) || !strings.HasSuffix(got, "\u00e9\"") {
			t.Errorf("%U in a text gave %q", r, got)
		}
		document, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		var back string
		safe := escape(document)
		if err := json.Unmarshal(safe, &back); err != nil || back != text || bytes.ContainsRune(safe, r) {
			t.Errorf("%U in JSON gave %q, %v", r, safe, err)
		}
	}
}

func TestArguments(t *testing.T) {
	c := newCommand(t)
	program := testbed.Program(t, "script")
	file := put(t, "media.avi", empty)
	for _, arguments := range [][]string{
		{"probe", "--json", "--program", program, file},
		{"probe", file, "--json", "--program", program},
		{"probe", "--json", file, "-program=" + program},
		{"probe", "--program", program, "--json=true", "--", file},
	} {
		got := call(t, c, arguments...)
		got.want(t, 0, "")
		got.parse(t)
	}
	for _, test := range []struct {
		arguments []string
		message   string
	}{
		{nil, "name a command"},
		{[]string{file}, "unknown command"},
		{[]string{"help", "probe"}, "no arguments"},
		{[]string{"probe"}, "name a file"},
		{[]string{"probe", "--"}, "name a file"},
		{[]string{"probe", "--", file, "--json"}, "another: --json"},
		{[]string{"probe", file, "--", file}, "only one file"},
		{[]string{"probe", "--yaml", file}, "unknown flag: --yaml"},
		{[]string{"probe", file, "--program"}, "needs an argument"},
		{[]string{"probe", file, "--program", ""}, "names no file"},
		{[]string{"probe", file, "--backend", "docker"}, "not auto, native or wazero"},
		{[]string{"probe", file, "--backend", "wazero", "--program", program}, "wazero cannot"},
		// The value of a flag is never the end of the flags.
		{[]string{"probe", "--program", "--", file, "--yaml"}, "unknown flag: --yaml"},
		{[]string{"packets", file}, "add --json"},
		{[]string{"packets", "--json=false", file}, "add --json"},
		{[]string{"packets", "--json", "--tags", file}, "unknown flag: --tags"},
	} {
		if got := call(t, c, test.arguments...); got.code != 2 || got.out != "" || !strings.Contains(got.messages, test.message) {
			t.Errorf("%q ended with %+v, want %q", test.arguments, got, test.message)
		}
	}
}

func TestHelp(t *testing.T) {
	c := newCommand(t)
	for want, calls := range map[string][][]string{
		usage:        {{"help"}, {"--help"}, {"-h"}},
		probeUsage:   {{"probe", "--help"}, {"probe", "file", "-h"}},
		packetsUsage: {{"packets", "--help"}},
	} {
		for _, arguments := range calls {
			got := call(t, c, arguments...)
			got.want(t, 0, "")
			if got.out != want {
				t.Errorf("%q printed %q", arguments, got.out)
			}
		}
	}
}

func TestVersion(t *testing.T) {
	c := newCommand(t)
	got := call(t, c, "--version")
	got.want(t, 0, "")
	if !strings.HasPrefix(got.out, "mediabox 1.2.3\n") || strings.Contains(got.out, "LGPL") {
		t.Errorf("without the files, it printed %q", got.out)
	}
	c.files = fstest.MapFS{embedded.ModulePath: {}}
	got = call(t, c, "--version")
	got.want(t, 0, "")
	if !strings.HasPrefix(got.out, "mediabox 1.2.3\n") || !strings.Contains(got.out, "LGPL 2.1 or later") ||
		!strings.Contains(got.out, "https://github.com/jimeh/mediabox/releases/tag/"+embedded.Release()+"\n") {
		t.Errorf("with the files, it printed %q", got.out)
	}
}

func TestLimits(t *testing.T) {
	c := newCommand(t)
	program := testbed.Program(t, "script")
	file := put(t, "media.avi", empty)
	for _, test := range []struct{ limit, message string }{
		{"memory", "NAME=VALUE"},
		{"total=1s", "the name is not"},
		{"=1", "the name is not"},
		{"bytes=", "not a whole number"},
		{"bytes=0", "above 0"},
		{"bytes=-1MiB", "above 0"},
		{"bytes=1.5MiB", "not a whole number"},
		{"bytes=1MB", "not a whole number"},
		{"bytes=8589934592GiB", "too large"},
		{"output=9223372036854775808", "too large"},
		{"requests=-9223372036854775809", "above 0"},
		{"requests=1KiB", "not a whole number"},
		{"work=0s", "above 0"},
		{"work=-1s", "above 0"},
		{"time=10", "the time is not"},
		{"time=9999999h", "the time is not"},
		// These come from the library.
		{"memory=2GiB", "above 1 GiB"},
		{"memory=64KiB", "below what the module starts with"},
	} {
		got := call(t, c, "probe", "--json", "--program", program, "--limit", test.limit, file)
		if got.code != 2 || got.out != "" || !strings.Contains(got.messages, test.message) {
			t.Errorf("%s ended with %+v, want %q", test.limit, got, test.message)
		}
	}

	// The run gets each limit, and its error says how to raise it.
	size := len(empty)
	for _, test := range []struct {
		limit  string
		script testbed.Script
		reason mediabox.Reason
	}{
		{"memory=1MiB", testbed.Script(nil).Grow().Trap(), mediabox.ReasonMemory},
		{fmt.Sprintf("bytes=%d", size-1), empty, mediabox.ReasonBytes},
		{"requests=1", testbed.Script(nil).Read(0, 1), mediabox.ReasonRequests},
		{"output=1KiB", empty.Record(wire.RecordFile, strings.Repeat("x", 1<<10)), mediabox.ReasonOutput},
		{"work=1ms", testbed.Script(nil).Loop(), mediabox.ReasonWork},
		{"time=1ms", testbed.Script(nil).Loop(), mediabox.ReasonTime},
	} {
		got := call(t, c, "probe", "--json", "--program", program, "--limit", test.limit, put(t, "media.avi", test.script))
		name, _, _ := strings.Cut(test.limit, "=")
		got.want(t, 1, "which was "+strings.TrimPrefix(test.limit, name+"=")+": raise it with --limit "+name+"=VALUE")
		if document := got.parse(t); document.reason() != string(test.reason) || document.Facts != nil || document.Report == nil {
			t.Errorf("%s gave %s", test.limit, got.out)
		}
	}
}

// A list needs limits that grow with the file, also if that is larger than any
// disk.
func TestPacketLimits(t *testing.T) {
	const most = 1<<63 - 1
	for size, want := range map[int64][2]int64{
		0: {64 << 20, 1000}, 1 << 30: {64<<20 + 2<<30, 1000 + 1<<18}, most: {most, 1000 + most>>12},
	} {
		if got := packetLimits(size); got.ReadBytes != want[0] || got.Requests != want[1] {
			t.Errorf("for %d, the limits are %+v", size, got)
		}
	}
	// Only the limit of the flag changes.
	script := testbed.Script(nil).Read(0, 1).Read(0, 1)
	got := call(t, newCommand(t), "packets", "--json", "--program", testbed.Program(t, "script"), "--limit", "requests=2",
		put(t, "media.avi", script))
	got.want(t, 1, "--limit requests=")
	if document := got.parse(t); document.Packets == nil || document.reason() != string(mediabox.ReasonRequests) {
		t.Errorf("it printed %s", got.out)
	}
}

// A limit can end the run between a time base and the first packets of its stream.
func TestNoPacketsOfStream(t *testing.T) {
	script := listed()
	script = script[:6+binary.LittleEndian.Uint32(script[2:])].Code(-1094995529)
	got := call(t, newCommand(t), "packets", "--json", "--program", testbed.Program(t, "script"), put(t, "media.avi", script))
	got.want(t, 1, "the file is damaged")
	if document := got.parse(t); document.Streams == nil || document.Packets == nil || len(*document.Streams) > 0 || len(*document.Packets) > 0 {
		t.Errorf("it printed %s", got.out)
	}
}

func TestNoResult(t *testing.T) {
	file := put(t, "media.avi", empty)
	for _, test := range []struct {
		name      string
		arguments []string
		reason    string
		message   string
		started   bool
	}{
		{"a missing file", []string{file + "x"}, reasonOpen, "x: it cannot be opened: ", false},
		{"an empty path", []string{""}, reasonOpen, `mediabox: "": it cannot be opened: `, false},
		{"a folder", []string{t.TempDir()}, reasonOpen, "it is a folder", false},
		{"no built files", []string{file}, "start", releases, false},
		{"no built files for wazero", []string{file, "--backend", "wazero"}, "start", releases, false},
		{"a missing program", []string{file, "--program", file + "x"}, "start", "the native program cannot be started", false},
		{"a program that crashes", []string{file, "--program", testbed.Program(t, "crash")}, "crash", "crashed", false},
		{
			"a damaged file",
			[]string{put(t, "a.avi", testbed.Script(nil).Code(-1094995529)), "--program", testbed.Program(t, "script")},
			"invalid", "damaged", true,
		},
	} {
		for _, command := range []string{probe, packets} {
			t.Run(test.name+" "+command, func(t *testing.T) {
				got := call(t, newCommand(t), append([]string{command, "--json"}, test.arguments...)...)
				got.want(t, 1, test.message)
				// Only the path that the user typed may be in a message.
				if strings.Count(got.messages, "\n") != 1 || strings.Contains(got.out, filepath.Dir(file)) {
					t.Errorf("it printed %+v", got)
				}
				document := got.parse(t)
				if document.reason() != test.reason || document.Facts != nil || (document.Report != nil) != test.started {
					t.Errorf("the document is %s", got.out)
				}
			})
		}
	}
	got := call(t, newCommand(t), "probe", file+"x")
	if got.want(t, 1, "it cannot be opened"); got.out != "" {
		t.Errorf("without --json, it printed %q", got.out)
	}
}

// readerFunc is a file for command.open.
type readerFunc func(b []byte, offset int64) (int, error)

func (f readerFunc) ReadAt(b []byte, offset int64) (int, error) { return f(b, offset) }

func TestReadError(t *testing.T) {
	c := newCommand(t)
	c.open = func(string) (io.ReaderAt, int64, error) {
		return readerFunc(func([]byte, int64) (int, error) {
			return 0, &fs.PathError{Op: "read", Path: "/a/secret", Err: errors.New("bad\x1bsector")}
		}), 10, nil
	}
	got := call(t, c, "probe", "--json", "--program", testbed.Program(t, "script"), "disk.avi")
	got.want(t, 1, `mediabox: disk.avi: the file could not be read: "bad\x1bsector"`)
	if document := got.parse(t); document.reason() != "storage" || strings.Contains(got.out+got.messages, "secret") {
		t.Errorf("it printed %+v", got)
	}
}

// A signal ends a run that computes, and one whose storage never answers.
func TestInterrupt(t *testing.T) {
	program := testbed.Program(t, "script")
	script := testbed.Script(nil).Loop()
	for _, test := range []struct {
		name   string
		signal os.Signal
		code   int
		hangs  bool
	}{
		{"SIGINT", syscall.SIGINT, 130, false},
		{"SIGTERM", syscall.SIGTERM, 143, false},
		{"SIGHUP", syscall.SIGHUP, 129, true},
	} {
		for _, command := range []string{probe, packets} {
			t.Run(test.name+" "+command, func(t *testing.T) {
				signals := make(chan os.Signal, 1)
				restored := false
				ctx := interruptible(signals, func() { restored = true })
				hold := make(chan struct{})
				defer close(hold)
				c := newCommand(t)
				c.open = func(string) (io.ReaderAt, int64, error) {
					return readerFunc(func(b []byte, offset int64) (int, error) {
						// The run has started, because it reads.
						signals <- test.signal
						if test.hangs {
							<-hold
						}
						return copy(b, script[offset:]), nil
					}), int64(len(script)), nil
				}
				got := callWith(t, c, ctx, command, "--json", "--program", program, "media.avi")
				got.want(t, test.code, "canceled")
				if document := got.parse(t); document.reason() != "canceled" || document.Report == nil || document.Packets != nil {
					t.Errorf("it printed %s", got.out)
				}
				if !restored {
					t.Error("a second signal would not end the program")
				}
			})
		}
	}
	// It can also come while the engine starts, and then there is no report.
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(interrupt{syscall.SIGINT})
	got := callWith(t, newCommand(t), ctx, "probe", "--json", "--program", program, put(t, "media.avi", empty))
	got.want(t, 130, "canceled")
	if document := got.parse(t); document.reason() != "canceled" || document.Report != nil {
		t.Errorf("it printed %s", got.out)
	}
}

// writerFunc is a standard output that can fail.
type writerFunc func(b []byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestFullDisk(t *testing.T) {
	program := testbed.Program(t, "script")
	file := put(t, "media.avi", empty)
	full := &fs.PathError{Op: "write", Path: "/dev/stdout", Err: errors.New("no space left")}
	const message = "standard output cannot be written: no space left\n"
	for _, arguments := range [][]string{
		{"--version"},
		{"--help"},
		{"probe", "--program", program, file},
		{"probe", "--json", "--program", program, file},
		{"probe", "--json", file + "x"},
		{"packets", "--json", "--program", program, put(t, "list.avi", listed())},
	} {
		var messages bytes.Buffer
		out := writerFunc(func([]byte) (int, error) { return 0, full })
		if code := newCommand(t).main(t.Context(), arguments, out, &messages); code != 1 || !strings.HasSuffix(messages.String(), message) {
			t.Errorf("%q ended with %d and %q", arguments, code, &messages)
		}
	}

	// A list is written in parts. Here only the last one fails.
	long := listed()
	for range 20 {
		long = long.Record(wire.RecordPackets, strings.Repeat(packetRecord(0, 0, 0, 0, 0, 0), 100))
	}
	written := 0
	out := writerFunc(func(b []byte) (int, error) {
		if bytes.HasSuffix(b, []byte("\n}\n")) {
			return 0, full
		}
		written += len(b)
		return len(b), nil
	})
	var messages bytes.Buffer
	code := newCommand(t).main(t.Context(), []string{"packets", "--json", "--program", program, put(t, "long.avi", long)}, out, &messages)
	if code != 1 || !strings.HasSuffix(messages.String(), message) || written == 0 {
		t.Errorf("after %d bytes, it ended with %d and %q", written, code, &messages)
	}
}

// wave returns a tenth of a second of silence as a WAV file.
func wave() []byte {
	const rate, frame, frames = 48000, 4, 4800
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), 36+frames*frame)
	b = binary.LittleEndian.AppendUint32(append(b, "WAVEfmt "...), 16)
	b = binary.LittleEndian.AppendUint16(b, 1)
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*frame)
	b = binary.LittleEndian.AppendUint16(b, frame)
	b = binary.LittleEndian.AppendUint16(b, 16)
	b = binary.LittleEndian.AppendUint32(append(b, "data"...), frames*frame)
	return append(b, make([]byte, frames*frame)...)
}

// The built files work, and without the native program wazero takes over.
func TestBuilt(t *testing.T) {
	files := testbed.BuiltFiles(t)
	module, err := fs.ReadFile(files, embedded.ModulePath)
	if err != nil {
		t.Fatal(err)
	}
	onlyModule := fstest.MapFS{embedded.ModulePath: {Data: module}}
	native := []string{"--backend", "native"}
	if _, err := fs.Stat(files, embedded.ProgramPath(runtime.GOOS, runtime.GOARCH)); err != nil {
		files, native = onlyModule, nil
	}
	file := put(t, "sound.wav", wave())
	c := newCommand(t)

	c.files = files
	got := call(t, c, append([]string{"probe", file}, native...)...)
	if got.code != 0 || !strings.Contains(got.out, "wav") || !strings.Contains(got.out, "pcm_s16le, 2 channels, 48 kHz") {
		t.Errorf("the summary is %+v", got)
	}
	got = call(t, c, append([]string{"packets", "--json", file}, native...)...)
	if document := got.parse(t); got.code != 0 || document.Packets == nil || len(*document.Packets) == 0 {
		t.Errorf("the list is %+v", got)
	}

	c.files = onlyModule
	got = call(t, c, "probe", "--json", file)
	got.want(t, 0, "using the slower wazero, because")
	if document := got.parse(t); document.Report.Backend != "wazero" || document.Facts.Format != "wav" {
		t.Errorf("wazero gave %s", got.out)
	} else if sound := document.Facts.Streams[0].Audio; *sound.Channels != 2 || sound.ChannelLayout != nil {
		t.Errorf("the file does not say which channels it has, but this does: %s", got.out)
	}

	c.files = fstest.MapFS{embedded.ModulePath: {Data: module[1:]}}
	call(t, c, "probe", file).want(t, 1, "the built files in this program are damaged")
}
