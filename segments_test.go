package mediabox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

// writer is a function that is an io.Writer.
type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

func partOf(streams ...uint32) entry {
	var b []byte
	for _, s := range streams {
		b = binary.LittleEndian.AppendUint32(b, s)
	}
	return entry{wire.RecordPart, string(b)}
}

func partEnd(refused uint64, cut uint32, start time.Duration) entry {
	b := binary.LittleEndian.AppendUint64(nil, refused)
	b = binary.LittleEndian.AppendUint32(b, cut)
	return entry{wire.RecordPartEnd, string(binary.LittleEndian.AppendUint64(b, uint64(start.Microseconds())))}
}

func codecsOf(tracks string) entry {
	return entry{wire.RecordCodecs, `{"tracks":[` + tracks + `]}`}
}

func scriptOf(entries ...entry) testbed.Script {
	script := testbed.Script(nil)
	for _, e := range entries {
		script = script.Record(e.kind, e.data)
	}
	return script
}

// A film in stream 0 with the sound in stream 2, and its list with three key frames.
var (
	filmTracks = Tracks{Film: new(0), Sound: []int{2}}
	filmKeys   = &KeyFrames{Frames: []KeyFrame{
		{Start: 0, Time: 10, Position: 100, Fragment: -1},
		{Start: 2 * time.Second, Time: 2010, Position: 200, Fragment: 150},
		{Start: 2500 * time.Millisecond, Time: 2510, Position: 300, Fragment: 250},
	}}
	soundTracks = Tracks{Film: new(0), NoFilm: true, Sound: []int{2}}
	filmCodecs  = codecsOf(`{"index":0,"codec":"hvc1.2.4.L150.90","supplemental":"dvh1.08.06/db1p"},{"index":2}`)
	// The head has to fit to a part with the tracks 1 and 3.
	goodSegment = []entry{
		partOf(0, 2), {wire.RecordMedia, string(goodFragment(10))}, {wire.RecordMedia, string(goodFragment(30))}, partEnd(2, 1, -time.Minute),
	}
)

func writeScript(t *testing.T, e *Engine, script testbed.Script, w io.Writer, limits Limits) (*Part, Report, error) {
	t.Helper()
	return e.WriteSegment(t.Context(), scriptSource(script), w, SegmentOptions{
		Limits: limits, Tracks: filmTracks, Keys: filmKeys, From: 1, To: 2,
	})
}

// Both runners hand the same bytes to the writer, in the order of the module.
func TestWriteSegment(t *testing.T) {
	want := string(goodFragment(10)) + string(goodFragment(30))
	for _, e := range []*Engine{
		newTestEngine(t, Config{Program: testbed.Program(t, "script")}, builtFiles{}),
		newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)}),
	} {
		var got bytes.Buffer
		part, report, err := writeScript(t, e, scriptOf(goodSegment...), &got, Limits{})
		wantReason(t, "", report, err)
		if !reflect.DeepEqual(part, &Part{Tracks: filmTracks, Start: -time.Minute, Refused: 2, Cut: true}) {
			t.Errorf("%v: got %+v", e.Backend(), part)
		}
		if got.String() != want || report.WrittenBytes != int64(len(want)) {
			t.Errorf("%v: %d bytes were written, and the report says %d", e.Backend(), got.Len(), report.WrittenBytes)
		}
	}
}

func TestWriteHeader(t *testing.T) {
	e := pipedEngine(t, testbed.Serve)
	header := movieHeader(1, 3)
	script := scriptOf(partOf(0, 2), filmCodecs, entry{wire.RecordMedia, string(header[:50])}, entry{wire.RecordMedia, string(header[50:])}, partEnd(0, 0, 0))
	want := &Part{Tracks: filmTracks, Codecs: []TrackCodec{{0, "hvc1.2.4.L150.90", "dvh1.08.06/db1p"}, {Stream: 2}}}
	// Without a film in the options, the module says which one it took.
	for _, film := range []*int{nil, new(0)} {
		var got bytes.Buffer
		part, report, err := e.WriteHeader(t.Context(), scriptSource(script), &got, HeaderOptions{Tracks: Tracks{Film: film, Sound: []int{2, 7}}})
		wantReason(t, "", report, err)
		if !reflect.DeepEqual(part, want) || !bytes.Equal(got.Bytes(), header) {
			t.Errorf("got %+v and %d bytes", part, got.Len())
		}
		if report.Limits != DefaultLimits() {
			t.Errorf("the limits are %+v", report.Limits)
		}
	}
}

// The film can come after its sound in the file, and a caller who does not know which
// stream it is can ask for the sound of all of them.
func TestWriteHeaderWithFilmBehindSound(t *testing.T) {
	e := pipedEngine(t, testbed.Serve)
	script := scriptOf(partOf(2, 0), codecsOf(`{"index":2},{"index":0}`), entry{wire.RecordMedia, string(movieHeader(1, 3))}, partEnd(0, 0, 0))
	part, report, err := e.WriteHeader(t.Context(), scriptSource(script), io.Discard, HeaderOptions{Tracks: Tracks{Sound: []int{0, 1, 2}}})
	wantReason(t, "", report, err)
	if !reflect.DeepEqual(part, &Part{Tracks: Tracks{Film: new(2), Sound: []int{0}}, Codecs: []TrackCodec{{Stream: 2}, {Stream: 0}}}) {
		t.Errorf("got %+v", part)
	}
}

// The module names the film first, but a part with only sound may not have its track.
func TestPartWithoutFilm(t *testing.T) {
	e := pipedEngine(t, testbed.Serve)
	codecs := codecsOf(`{"index":2,"codec":"mp4a.40.2"}`)
	for _, test := range []struct {
		name    string
		reason  Reason
		entries []entry
	}{
		{"as it should be", "", []entry{partOf(0, 2), codecs, {wire.RecordMedia, string(movieHeader(3))}, partEnd(0, 0, -time.Second)}},
		{"with the film", ReasonProtocol, []entry{partOf(0, 2), codecs, {wire.RecordMedia, string(movieHeader(1, 3))}, partEnd(0, 0, 0)}},
		{"with the codec of the film", ReasonProtocol, []entry{partOf(0, 2), filmCodecs}},
		{"without sound", ReasonProtocol, []entry{partOf(0)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			part, report, err := e.WriteHeader(t.Context(), scriptSource(scriptOf(test.entries...)), io.Discard,
				HeaderOptions{Tracks: Tracks{NoFilm: true, Sound: []int{2, 7}}})
			wantReason(t, test.reason, report, err)
			want := &Part{Tracks: soundTracks, Start: -time.Second, Codecs: []TrackCodec{{2, "mp4a.40.2", ""}}}
			if test.reason == "" && !reflect.DeepEqual(part, want) {
				t.Errorf("got %+v", part)
			}
		})
	}
}

// Only a segment to which the module wrote nothing is empty.
func TestEmptySegment(t *testing.T) {
	e := pipedEngine(t, testbed.Serve)
	media := entry{wire.RecordMedia, string(goodFragment(10))}
	for _, tracks := range []Tracks{filmTracks, soundTracks} {
		for _, empty := range []bool{true, false} {
			entries := []entry{partOf(0, 2), partEnd(0, 0, 0)}
			if !empty {
				entries = []entry{partOf(0, 2), media, partEnd(0, 0, 0)}
			}
			if !empty && tracks.NoFilm { // the fragment has the film, too
				continue
			}
			var got bytes.Buffer
			part, report, err := e.WriteSegment(t.Context(), scriptSource(scriptOf(entries...)), &got,
				SegmentOptions{Tracks: tracks, Keys: filmKeys, To: 1})
			wantReason(t, "", report, err)
			if part == nil || part.Empty != empty || (got.Len() == 0) != empty || part.Codecs != nil {
				t.Errorf("%+v: got %+v and %d bytes, want Empty to be %v", tracks, part, got.Len(), empty)
			}
		}
	}
}

// The names of codecs get into playlists, so nothing but their known forms is taken.
func TestCodecNames(t *testing.T) {
	film := func(codec, supplemental string) entry {
		return codecsOf(`{"index":0,"codec":"` + codec + `","supplemental":"` + supplemental + `"},{"index":2}`)
	}
	sound := func(codec string) entry { return codecsOf(`{"index":0},{"index":2,"codec":"` + codec + `"}`) }
	check := func(want error, job wire.Job, entries ...entry) {
		t.Helper()
		r := newPartRecords(job, filmTracks, nil)
		if err := addAll(r, entries); err != want {
			t.Errorf("%q: got %v, want %v", entries[len(entries)-1].data, err, want)
		}
	}
	tracks := partOf(0, 2)
	for _, c := range [][2]string{
		{"avc1.64001f"},
		{"hvc1.1.6.L93.B0"},
		{"hvc1.A31.FFFFFFFF.H255.FF.FF.FF.FF.FF.FF"},
		{"hvc1.2.4.L150"},
		{"hvc1.2.4.L150.90", "dvh1.08.07/db4h"},
		{"dvh1.05.13"},
		{"av01.0.04M.10"},
		{"av01.2.31H.12.1.113.09.16.255.1"},
		{"av01.0.08M.10.0.110.09.16.09.0", "dav1.10.06/db1p"},
		{"vp09.02.51.10"},
	} {
		check(errOrder, wire.JobHeader, tracks, film(c[0], c[1])) // which is only that the end is missing
	}
	for _, c := range []string{"mp4a.40.2", "mp4a.40.42", "mp4a.6B", "mp4a.69", "ac-3", "ec-3", "Opus", "fLaC"} {
		check(errOrder, wire.JobHeader, tracks, sound(c))
	}
	for _, c := range [][2]string{
		{"avc1"},
		{"avc1.64001F"},
		{"avc1.64001f0"},
		{"hvc1.2.4.X150"},
		{"hvc1.2.4.L150.90.1.1.1.1.1.1"},
		{"hev1.1.6.L93.B0"},
		{"dvh1.05.14"},
		{"dvh1.05.00"},
		{"dvh1.08.06"},
		{"vp9"},
		{"vp09.00.10.08,x"},
		{"mp4a.40.2"},
		{"some text"},
		{"", "dvh1.08.07/db1p"},
		{"avc1.64001f", "dvh1.08.07/db1p"},
		{"hvc1.2.4.L150.90", "dav1.10.07/db1p"},
		{"hvc1.2.4.L150.90", "dvh1.08.07/db3p"},
		{"avc1.64001f\\n"},
		{"hvc1.2.4.L150.90 dvh1.08.07/db1p"},
		{"hvc1.2.4.L150.90 dvh1.08.07/db1p", "dvh1.08.07/db1p"},
		{" avc1.64001f"},
	} {
		check(errContent, wire.JobHeader, tracks, film(c[0], c[1]))
	}
	for _, c := range []string{"mp4a.40", "mp4a.40.0", "mp4a.6b", "opus", "avc1.64001f", "flac"} {
		check(errContent, wire.JobHeader, tracks, sound(c))
	}
	both := codecsOf(`{"index":0},{"index":2}`)
	check(errOrder, wire.JobHeader, both)
	check(errOrder, wire.JobHeader, tracks, both, both)
	check(errOrder, wire.JobHeader, tracks, partEnd(0, 0, 0))
	check(errOrder, wire.JobHeader, tracks, codecsOf(`{"index":2},{"index":0}`))
	check(errOrder, wire.JobHeader, tracks, codecsOf(`{"index":0},{"codec":"ac-3"}`))
	check(errCount, wire.JobHeader, tracks, codecsOf(`{"index":0}`))
	check(errCount, wire.JobHeader, tracks, codecsOf(`{"index":0},{"index":2},{"index":3}`))
	check(errContent, wire.JobHeader, tracks, entry{wire.RecordCodecs, `{"codecs":[]}`})
	check(errKind, wire.JobSegment, tracks, both)
	check(errKind, wire.JobProbe, both)
}

func TestPartsThatAreRefused(t *testing.T) {
	media := entry{wire.RecordMedia, string(goodFragment(10))}
	for _, test := range []struct {
		name    string
		want    error
		entries []entry
	}{
		{"nothing", errOrder, nil},
		{"no end", errOrder, []entry{partOf(0, 2), media}},
		{"no tracks", errContent, []entry{partOf()}},
		{"half a track", errContent, []entry{{wire.RecordPart, "\x00\x00"}}},
		{"no film", errContent, []entry{partOf(2)}},
		{"another track", errContent, []entry{partOf(0, 1)}},
		{"tracks in another order", errContent, []entry{partOf(2, 0)}},
		{"the film twice", errContent, []entry{partOf(0, 0)}},
		{"a track twice", errContent, []entry{partOf(0, 2, 2)}},
		{"a track that is too large", errContent, []entry{partOf(0, 256)}},
		{"tracks twice", errOrder, []entry{partOf(0), partOf(0)}},
		{"media in front", errOrder, []entry{media}},
		{"media behind the end", errOrder, []entry{partOf(0, 2), partEnd(0, 0, 0), media}},
		{"two ends", errOrder, []entry{partOf(0), partEnd(0, 0, 0), partEnd(0, 0, 0)}},
		{"an end in front", errOrder, []entry{partEnd(0, 0, 0)}},
		{"half an end", errContent, []entry{partOf(0), {wire.RecordPartEnd, "\x00"}}},
		{"cut by 2", errContent, []entry{partOf(0), partEnd(0, 2, 0)}},
		{"a start behind 0", errContent, []entry{partOf(0), partEnd(0, 0, time.Microsecond)}},
		{"a start that is too early", errContent, []entry{partOf(0), partEnd(0, 0, -time.Minute-time.Microsecond)}},
		{"too many refused", errContent, []entry{partOf(0), partEnd(math.MaxInt32+1, 0, 0)}},
		{"media that ends early", errBox, []entry{partOf(0, 2), {media.kind, media.data[:95]}, partEnd(0, 0, 0)}},
		{"media that is none", errBox, []entry{partOf(0, 2), {media.kind, "<script>"}}},
		{"a track that is not in the part", errBoxTrack, []entry{partOf(0), media}},
		{"a record of another job", errKind, []entry{partOf(0), {wire.RecordTimeBase, string(timeBase(0, 1, 2))}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := newSegmentRecords(SegmentOptions{Tracks: filmTracks, Keys: filmKeys, To: 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := addAll(r, test.entries); err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
	for _, job := range []wire.Job{wire.JobProbe, wire.JobPackets, wire.JobKeyFrames} {
		if err := newRecords(job, 0).add(media.kind, []byte(media.data)); err != errKind {
			t.Errorf("job %d: got %v for media", job, err)
		}
	}
}

// What the checks refuse does not reach the writer, and neither does anything after it.
func TestRefusedMediaIsNotWritten(t *testing.T) {
	good, bad := string(goodFragment(10)), string(goodFragment(10)[:60])+strings.Repeat("?", 60)
	var got bytes.Buffer
	part, report, err := writeScript(t, pipedEngine(t, testbed.Serve),
		scriptOf(partOf(0, 2), entry{wire.RecordMedia, good + bad}, entry{wire.RecordMedia, good}, partEnd(0, 0, 0)), &got, Limits{})
	wantReason(t, ReasonProtocol, report, err)
	if part != nil || got.Len() != 0 {
		t.Errorf("got %+v, and %d bytes were written", part, got.Len())
	}
}

func TestWriterThatFails(t *testing.T) {
	broken := errors.New("the socket of 192.0.2.1 is closed")
	for _, test := range []struct {
		name    string
		write   writer
		cause   error
		text    string
		written int64
	}{
		{"an error", func([]byte) (int, error) { return 0, broken }, broken, "", 0},
		{"an error after some bytes", func([]byte) (int, error) { return 7, broken }, broken, "", 7},
		{"too few bytes", func([]byte) (int, error) { return 7, nil }, io.ErrShortWrite, ": it took too little", 7},
		{"a negative count", func([]byte) (int, error) { return -1, nil }, nil, ": it returned an impossible count", 0},
		{"too many bytes", func(p []byte) (int, error) { return len(p) + 1, nil }, nil, ": it returned an impossible count", int64(len(goodFragment(10)))},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			write := writer(func(p []byte) (int, error) { calls++; return test.write(p) })
			part, report, err := writeScript(t, pipedEngine(t, testbed.Serve), scriptOf(goodSegment...), write, Limits{})
			wantReason(t, ReasonWriter, report, err)
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Errorf("%v does not wrap %v", err, test.cause)
			}
			if want := "mediabox: the result could not be written" + test.text; err.Error() != want {
				t.Errorf("the text is %q, want %q", err, want)
			}
			if part != nil || calls != 1 || report.WrittenBytes != test.written {
				t.Errorf("got %+v after %d calls, and %d bytes", part, calls, report.WrittenBytes)
			}
		})
	}
}

// A writer that does not return must not keep the run, and its late result must not get
// anywhere. What it got stays as it was.
func TestWriterThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release, got := make(chan struct{}), make(chan string, 1)
		write := writer(func(p []byte) (int, error) {
			<-release
			got <- string(p)
			return len(p), nil
		})
		_, report, err := writeScript(t, pipedEngine(t, testbed.Serve), scriptOf(goodSegment...), write, Limits{Total: time.Minute})
		wantReason(t, ReasonTime, report, err)
		if report.Total != time.Minute || report.Writing != time.Minute || report.Storage != 0 || report.Work != 0 || report.WrittenBytes != 0 {
			t.Errorf("got %+v", report)
		}
		close(release)
		if p := <-got; p != string(goodFragment(10)) {
			t.Errorf("the writer has %q", p)
		}
	})
}

// Waiting for the writer is not work.
func TestWriterThatIsSlow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		write := writer(func(p []byte) (int, error) {
			time.Sleep(40 * time.Second)
			return len(p), nil
		})
		_, report, err := writeScript(t, pipedEngine(t, testbed.Serve), scriptOf(goodSegment...), write, Limits{Work: time.Second, Total: 2 * time.Minute})
		wantReason(t, "", report, err)
		if report.Writing != 80*time.Second || report.Work != 0 || report.Total != 80*time.Second {
			t.Errorf("got %+v", report)
		}
		// The clock for work goes on after that.
		script := scriptOf(goodSegment[:2]...).Loop()
		_, report, err = writeScript(t, pipedEngine(t, testbed.Serve), script, write, Limits{Work: time.Second, Total: 2 * time.Minute})
		wantReason(t, ReasonWork, report, err)
		if report.Writing != 40*time.Second || report.Work != time.Second {
			t.Errorf("got %+v", report)
		}
	})
}

func TestWriterAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	write := writer(func([]byte) (int, error) {
		cancel()
		return 0, ctx.Err()
	})
	_, report, err := pipedEngine(t, testbed.Serve).WriteSegment(ctx, scriptSource(scriptOf(goodSegment...)), write,
		SegmentOptions{Tracks: filmTracks, Keys: filmKeys, To: 3})
	wantReason(t, ReasonCanceled, report, err)
}

// What the module gets for a segment.
func TestSegmentParameters(t *testing.T) {
	const none = wire.NotSet
	keys := &KeyFrames{Stream: 1, Frames: []KeyFrame{
		{Start: 0, Time: 10, Position: 100, Fragment: 90},
		{Start: 2 * time.Second, Time: 2010, Position: -1, Fragment: -1},
		{Start: 2900 * time.Millisecond, Time: 2910, Position: 300, Fragment: 250},
		{Start: 3100 * time.Millisecond, Time: 3110, Position: 400, Fragment: 350},
		{Start: 3901 * time.Millisecond, Time: 3911, Position: 500, Fragment: 450},
		{Start: 4100 * time.Millisecond, Time: 4110, Position: 600, Fragment: 550},
		{Start: 3100 * time.Millisecond, Time: 3110, Position: 700, Fragment: 650},
	}}
	sound := []int64{math.MinInt64 + 1, 0, 0, 1 << 62}
	for _, test := range []struct {
		name     string
		from, to int
		want     []int64
	}{
		{"the first one has the sound before it", 0, 2, []int64{none, none, none, 10, 100, 0, none, 2910, 2_900_000, 1}},
		{"reading starts where the place is known", 3, 4, []int64{10, 100, 90, 3110, 400, 1, 3_100_000, 3911, 3_901_000, 3073}},
		{"reading starts more than a second before", 4, 5, []int64{2910, 300, 250, 3911, 500, 0, 3_901_000, 4110, 4_100_000, 4097}},
		{"exactly a second is not enough", 5, 6, []int64{2910, 300, 250, 4110, 600, 0, 4_100_000, 3110, 3_100_000, 5121}},
		{"its time comes again, and the last one goes to the end of the file", 6, 7, []int64{10, 100, 90, 3110, 700, 1, 3_100_000, none, none, 6145}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := newSegmentRecords(SegmentOptions{
				Tracks: Tracks{Sound: []int{0, 63, 254}}, Keys: keys, From: test.from, To: test.to,
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := slices.Concat([]int64{1}, sound, []int64{0}, test.want); !reflect.DeepEqual(r.parameters, want) {
				t.Errorf("got  %d\nwant %d", r.parameters, want)
			}
		})
	}
	// The film alone and the sound alone are read from the same place.
	for _, test := range []struct {
		tracks Tracks
		want   []int64
	}{
		{Tracks{}, []int64{1, 0, 0, 0, 0, 0, 2910, 300, 250}},
		{Tracks{NoFilm: true, Sound: []int{2}}, []int64{1, 4, 0, 0, 0, 1, 2910, 300, 250}},
	} {
		r, err := newSegmentRecords(SegmentOptions{Tracks: test.tracks, Keys: keys, From: 5, To: 6})
		if err != nil {
			t.Fatal(err)
		}
		if got := r.parameters[:len(test.want)]; !slices.Equal(got, test.want) {
			t.Errorf("%+v: got %d, want %d", test.tracks, got, test.want)
		}
	}
}

func TestPartArguments(t *testing.T) {
	e := pipedEngine(t, testbed.Serve)
	wrong := func(name string, part *Part, report Report, err error) {
		t.Helper()
		var of *Error
		if part != nil || err == nil || errors.As(err, &of) || report.Reason != "" || report.Backend != Native {
			t.Errorf("%s: got %+v, %+v, %v", name, part, report, err)
		}
	}
	for name, tracks := range map[string]Tracks{
		"a film of -1": {Film: new(-1)}, "a film of 256": {Film: new(wire.MaxStreams)},
		"a sound of -1": {Sound: []int{1, -1}}, "a sound of 256": {Sound: []int{wire.MaxStreams}},
		"no film and no sound": {NoFilm: true},
	} {
		part, report, err := e.WriteHeader(t.Context(), scriptSource(nil), io.Discard, HeaderOptions{Tracks: tracks})
		wrong(name, part, report, err)
	}
	repeated := &KeyFrames{Frames: []KeyFrame{{Time: 0}, {Time: 40}, {Time: 40}, {Time: 80}}}
	for name, options := range map[string]SegmentOptions{
		"no list":             {To: 1},
		"a time again":        {Keys: repeated, From: 2, To: 3},
		"an end at it":        {Keys: repeated, To: 2},
		"a start below 0":     {Keys: filmKeys, From: -1, To: 1},
		"nothing":             {Keys: filmKeys, From: 1, To: 1},
		"an end too far":      {Keys: filmKeys, To: 4},
		"another film":        {Keys: filmKeys, To: 1, Tracks: Tracks{Film: new(1)}},
		"a sound of 256":      {Keys: filmKeys, To: 1, Tracks: Tracks{Sound: []int{wire.MaxStreams}}},
		"no film, no sound":   {Keys: filmKeys, To: 1, Tracks: Tracks{NoFilm: true}},
		"a list of no stream": {Keys: &KeyFrames{Stream: -1, Frames: filmKeys.Frames}, To: 1},
	} {
		part, report, err := e.WriteSegment(t.Context(), scriptSource(nil), io.Discard, options)
		wrong(name, part, report, err)
	}
	part, report, err := e.WriteSegment(t.Context(), scriptSource(nil), nil, SegmentOptions{Keys: filmKeys, To: 1})
	wrong("no writer", part, report, err)
}

func TestDefaultSegmentLimits(t *testing.T) {
	for size, output := range map[int64]int64{-1: 16 << 20, 0: 16 << 20, 3 << 30: 3<<30 + 16<<20, math.MaxInt64: math.MaxInt64} {
		want := DefaultKeyFrameLimits(size)
		want.Output = output
		if got := DefaultSegmentLimits(size); got != want {
			t.Errorf("%d bytes: got %+v, want %+v", size, got, want)
		}
	}
	source := scriptSource(scriptOf(goodSegment...))
	_, report, err := writeScript(t, pipedEngine(t, testbed.Serve), scriptOf(goodSegment...), io.Discard, Limits{Requests: 9})
	want := DefaultSegmentLimits(source.Size)
	want.Requests = 9
	if err != nil || report.Limits != want {
		t.Errorf("got %+v, %v, want %+v", report.Limits, err, want)
	}
}
