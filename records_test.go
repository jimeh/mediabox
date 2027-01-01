package mediabox

import (
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

func timeBase(stream uint32, num, den int32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, stream)
	b = binary.LittleEndian.AppendUint32(b, uint32(num))
	return binary.LittleEndian.AppendUint32(b, uint32(den))
}

func packet(stream, flags uint32, at int64) []byte {
	b := binary.LittleEndian.AppendUint32(nil, stream)
	b = binary.LittleEndian.AppendUint32(b, flags)
	for _, n := range []int64{at, at, 1, -1} {
		b = binary.LittleEndian.AppendUint64(b, uint64(n))
	}
	return binary.LittleEndian.AppendUint64(b, 7)
}

// keyFramesFrom says which stream the key frames are of, and if they came from an index.
func keyFramesFrom(stream, indexed uint32) entry {
	b := binary.LittleEndian.AppendUint32(nil, stream)
	return entry{wire.RecordKeyFramesFrom, string(binary.LittleEndian.AppendUint32(b, indexed))}
}

// keyFrame has no fragment.
func keyFrame(us, ticks, position int64) string { return keyFrameIn(us, ticks, position, -1) }

func keyFrameIn(us, ticks, position, fragment int64) string {
	var b []byte
	for _, n := range []int64{us, ticks, position, fragment} {
		b = binary.LittleEndian.AppendUint64(b, uint64(n))
	}
	return string(b)
}

func keyFrames(frames ...string) entry {
	return entry{wire.RecordKeyFrames, strings.Join(frames, "")}
}

type entry struct {
	kind wire.RecordKind
	data string
}

func addAll(r *records, entries []entry) error {
	for _, e := range entries {
		data := []byte(e.data)
		if err := r.add(e.kind, data); err != nil {
			return err
		}
		clear(data) // both runners use the memory again
	}
	return r.complete()
}

// headerPart is a record with a part of a codec header.
func headerPart(stream, size uint32, data string) entry {
	b := binary.LittleEndian.AppendUint32(nil, stream)
	b = binary.LittleEndian.AppendUint32(b, size)
	return entry{wire.RecordCodecHeader, string(b) + data}
}

// wholeHeader has the records of a codec header that is not left out.
func wholeHeader(stream uint32, data string) []entry {
	const most = wire.MaxRecord - wire.CodecHeaderHead
	var entries []entry
	for size := uint32(len(data)); len(data) > 0; {
		part := data[:min(most, len(data))]
		entries = append(entries, headerPart(stream, size, part))
		data = data[len(part):]
	}
	return entries
}

// dataStreams has a file with so many streams.
func dataStreams(count int) []entry {
	entries := []entry{{wire.RecordFile, fmt.Sprintf(`{"format":"avi","streams":%d}`, count)}}
	for i := range count {
		entries = append(entries, entry{wire.RecordStream, fmt.Sprintf(`{"index":%d,"kind":"data"}`, i)})
	}
	return entries
}

func ptr[T any](v T) *T { return &v }

func TestRecords(t *testing.T) {
	r := newRecords(wire.JobProbe, wire.FlagTags)
	err := addAll(r, []entry{
		{wire.RecordFile, `{"format":"matroska,webm","start_us":500000,"duration_us":60000000,"duration_from":"tail",
			"bit_rate":8000,"read_to_end":true,"streams":3,"chapters":1}`},
		{wire.RecordStream, `{"index":0,"kind":"video","codec":"hevc","profile":"Main 10","level":153,"time_base":[1,90000],
			"start_us":1500000,"duration_us":59000000,"end_us":12000000,"bit_rate":7000,"dispositions":["default","still_image"],
			"language":"pt-BR","video":{"width":3840,"height":2160,"sar":[1,1],"frame_rate":[24000,1001],
			"pixel_format":"yuv420p10le","depth":10,"field_order":"progressive","rotation":270,"range":"tv",
			"primaries":"bt2020","transfer":"smpte2084","matrix":"bt2020nc",
			"mastering":{"primaries":[[1,2],[3,4],[5,6],[7,8],[9,10],[11,12]],"white":[[13,14],[15,16]],"min":[0,10000],"max":[1000,1]},
			"light":{"max_cll":1000,"max_fall":400},"hdr10_plus":true,
			"dolby_vision":{"profile":8,"level":6,"compatibility":1,"rpu":true,"el":false,"bl":true},"key_frame":true}}`},
		{wire.RecordStream, `{"index":1,"kind":"audio","level":0,"audio":{"sample_rate":48000,"channels":6,"layout":"5.1(side)","depth":24}}`},
		{wire.RecordStream, `{"index":2,"kind":"video"}`},
		{wire.RecordChapter, `{"index":0,"start_us":0,"end_us":5000000}`},
		{wire.RecordStreamTags, `{"index":1,"tags":[["title","Ton\u0000 ü"]]}`},
		{wire.RecordFileTags, `{"tags":[["title","a"],["title","b"]]}`},
		{wire.RecordStreamTags, `{"index":1,"tags":[["x",""]]}`},
		{wire.RecordChapterTags, `{"index":0,"tags":[["title","one"]]}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	facts := Facts{
		Format: "matroska,webm", Start: ptr(500 * time.Millisecond), Duration: ptr(time.Minute),
		DurationFrom: DurationFromTail, BitRate: 8000, ReadToEnd: true,
		Streams: []Stream{
			{
				Index: 0, Kind: KindVideo, Codec: "hevc", Profile: "Main 10", Level: ptr(153), TimeBase: Rational{1, 90000},
				Start: ptr(time.Second), Duration: ptr(59 * time.Second), End: ptr(12 * time.Second), BitRate: 7000,
				Dispositions: []string{"default", "still_image"}, Language: "pt-BR",
				Video: &Video{
					Width: 3840, Height: 2160, SampleAspectRatio: Rational{1, 1}, FrameRate: Rational{24000, 1001},
					PixelFormat: "yuv420p10le", Depth: 10, FieldOrder: "progressive", Rotation: 270, Range: "tv",
					Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc",
					Mastering: &Mastering{
						Red:   Chromaticity{Rational{1, 2}, Rational{3, 4}},
						Green: Chromaticity{Rational{5, 6}, Rational{7, 8}},
						Blue:  Chromaticity{Rational{9, 10}, Rational{11, 12}},
						White: Chromaticity{Rational{13, 14}, Rational{15, 16}},
						Min:   Rational{0, 10000}, Max: Rational{1000, 1},
					},
					Light: &Light{MaxCLL: 1000, MaxFALL: 400}, HDR10Plus: true,
					DolbyVision: &DolbyVision{Profile: 8, Level: 6, Compatibility: 1, RPU: true, BL: true},
					KeyFrame:    true,
				},
			},
			{Index: 1, Kind: KindAudio, Level: ptr(0), Audio: &Audio{SampleRate: 48000, Channels: 6, Layout: "5.1(side)", Depth: 24}},
			{Index: 2, Kind: KindVideo, Video: &Video{}},
		},
		Chapters: []Chapter{{Start: ptr(time.Duration(0)), End: ptr(5 * time.Second)}},
	}
	if !reflect.DeepEqual(r.facts, facts) {
		t.Errorf("got\n%+v, want\n%+v", r.facts, facts)
	}
	tags := &Tags{
		File:     []Tag{{"title", "a"}, {"title", "b"}},
		Streams:  [][]Tag{nil, {{"title", "Ton\x00 ü"}, {"x", ""}}, nil},
		Chapters: [][]Tag{{{"title", "one"}}},
	}
	if !reflect.DeepEqual(r.tags, tags) {
		t.Errorf("got %+v, want %+v", r.tags, tags)
	}
}

// A damaged file can state any number.
func TestTimesThatNoDurationHolds(t *testing.T) {
	r := newRecords(wire.JobProbe, 0)
	err := addAll(r, []entry{
		{wire.RecordFile, `{"format":"avi","start_us":-9223372036854775807,"duration_us":-5,"streams":1,"chapters":0}`},
		{wire.RecordStream, `{"index":0,"kind":"data","start_us":7,"duration_us":9223372036854775807}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	stream := r.facts.Streams[0]
	if r.facts.Start != nil || r.facts.Duration != nil || stream.Duration != nil {
		t.Errorf("got %+v", r.facts)
	}
	if stream.Start == nil || *stream.Start != 7*time.Microsecond {
		t.Errorf("the stream starts at %v", stream.Start)
	}
}

func TestRecordsThatAreRefused(t *testing.T) {
	file := func(rest string) entry { return entry{wire.RecordFile, `{"format":"avi"` + rest + `}`} }
	stream := func(rest string) entry { return entry{wire.RecordStream, `{"index":0` + rest + `}`} }
	video := func(rest string) entry { return stream(`,"kind":"video","video":{` + rest + `}`) }
	tags := func(rest string) entry { return entry{wire.RecordFileTags, `{` + rest + `}`} }
	one := file(`,"streams":1`)
	dispositions := func(count int) entry {
		var names []string
		for i := range count {
			names = append(names, fmt.Sprintf(`"d%d"`, i))
		}
		return stream(`,"kind":"data","dispositions":[` + strings.Join(names, ",") + `]`)
	}
	// All the streams are there, so that only the number of the others can be wrong.
	leftOut := func(streams, others int) []entry {
		entries := dataStreams(streams)
		entries[0] = file(fmt.Sprintf(`,"streams":%d,"streams_left_out":%d`, streams, others))
		return entries
	}
	manyTags := tags(`"tags":[` + strings.Repeat(`["",""],`, 2999) + `["",""]]`)

	for _, test := range []struct {
		name    string
		want    error
		entries []entry
	}{
		{"nothing", errOrder, nil},
		{"a stream first", errOrder, []entry{stream(`,"kind":"data"`)}},
		{"two files", errOrder, []entry{file(``), file(``)}},
		{"a missing stream", errCount, []entry{one}},
		{"a stream too many", errCount, []entry{file(``), stream(`,"kind":"data"`)}},
		{"a missing chapter", errCount, []entry{file(`,"chapters":1`)}},
		{"a chapter too many", errCount, []entry{file(``), {wire.RecordChapter, `{"index":0}`}}},
		{"257 streams", errCount, []entry{file(`,"streams":257`)}},
		{"a stream left out after 255", errCount, leftOut(255, 1)},
		{"745 streams left out", errCount, leftOut(256, 745)},
		{"less than no streams left out", errContent, []entry{file(`,"streams":256,"streams_left_out":-1`)}},
		{"4097 chapters", errCount, []entry{file(`,"chapters":4097`)}},
		{"6000 tags", errCount, []entry{file(``), manyTags, manyTags}},
		{"less than no streams", errContent, []entry{file(`,"streams":-1`)}},
		{"a stream without an index", errOrder, []entry{one, {wire.RecordStream, `{"kind":"data"}`}}},
		{"a wrong index", errOrder, []entry{one, {wire.RecordStream, `{"index":1,"kind":"data"}`}}},
		{"tags of a stream that is not there", errOrder, []entry{one, {wire.RecordStreamTags, `{"index":0,"tags":[]}`}}},
		{"tags of stream -1", errOrder, []entry{file(``), {wire.RecordStreamTags, `{"index":-1,"tags":[]}`}}},
		{"file tags with an index", errContent, []entry{file(``), tags(`"index":0,"tags":[]`)}},
		{"a key that is too long", errContent, []entry{file(``), tags(`"tags":[["` + strings.Repeat("k", 129) + `",""]]`)}},
		{"a value that is too long", errContent, []entry{file(``), tags(`"tags":[["","` + strings.Repeat("v", 4097) + `"]]`)}},
		{"a tag of three texts", errContent, []entry{file(``), tags(`"tags":[["a","b","c"]]`)}},
		{"text that is not UTF-8", errContent, []entry{file(``), tags("\"tags\":[[\"a\",\"\xff\"]]")}},
		{"no format", errContent, []entry{{wire.RecordFile, `{}`}}},
		{"an unknown name", errContent, []entry{file(`,"title":"x"`)}},
		{"a name in capitals", errContent, []entry{file(`,"Streams":0`)}},
		{"a name twice", errContent, []entry{file(`,"streams":0,"streams":0`)}},
		{"more after the object", errContent, []entry{{wire.RecordFile, `{"format":"avi"}{}`}}},
		{"an unknown source of the duration", errContent, []entry{file(`,"duration_from":"guess"`)}},
		{"no kind", errContent, []entry{one, stream(``)}},
		{"an unknown kind", errContent, []entry{one, stream(`,"kind":"film"`)}},
		{"a codec with a line break", errContent, []entry{one, stream(`,"kind":"data","codec":"a\nb"`)}},
		{"a codec with other letters", errContent, []entry{one, stream(`,"kind":"data","codec":"é"`)}},
		{"a codec of 97 characters", errContent, []entry{one, stream(`,"kind":"data","codec":"` + strings.Repeat("a", 97) + `"`)}},
		{"a language with a space", errContent, []entry{one, stream(`,"kind":"data","language":"my film"`)}},
		{"an empty disposition", errContent, []entry{one, stream(`,"kind":"data","dispositions":[""]`)}},
		{"32 dispositions", errCount, []entry{one, dispositions(32)}},
		{"a disposition twice", errContent, []entry{one, stream(`,"kind":"data","dispositions":["dub","default","dub"]`)}},
		{"sound with a picture", errContent, []entry{one, stream(`,"kind":"audio","video":{}`)}},
		{"a time base of 1/0", errContent, []entry{one, stream(`,"kind":"data","time_base":[1,0]`)}},
		{"a negative width", errContent, []entry{one, video(`"width":-1`)}},
		{"a width that is too large", errContent, []entry{one, video(`"width":2147483648`)}},
		{"a turn of 360 degrees", errContent, []entry{one, video(`"rotation":360`)}},
		{"an unknown field order", errContent, []entry{one, video(`"field_order":"xx"`)}},
		{"five primaries", errContent, []entry{one, video(`"mastering":{"primaries":[[1,1],[1,1],[1,1],[1,1],[1,1]]}`)}},
		{"a white of 1/0", errContent, []entry{one, video(`"mastering":{"white":[[1,1],[1,0]]}`)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := addAll(newRecords(wire.JobProbe, wire.FlagTags), test.entries); err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
	t.Run("not 31 dispositions", func(t *testing.T) {
		if err := addAll(newRecords(wire.JobProbe, wire.FlagTags), []entry{one, dispositions(31)}); err != nil {
			t.Errorf("got %v", err)
		}
	})
	t.Run("tags that nobody asked for", func(t *testing.T) {
		if err := addAll(newRecords(wire.JobProbe, 0), []entry{file(``), tags(`"tags":[]`)}); err != errKind {
			t.Errorf("got %v", err)
		}
	})
}

func TestCodecHeaders(t *testing.T) {
	const most = wire.MaxCodecHeader
	large := strings.Repeat("\x00\xffab", most/4)
	binary := "\x01\x00\xff\n"
	left := func(size int) CodecHeader { return CodecHeader{Size: size} }
	whole := func(data string) CodecHeader { return CodecHeader{len(data), []byte(data)} }
	var full []entry // leaves room for one large header
	var fullWant []CodecHeader
	for i := range uint32(wire.MaxCodecHeaders/most - 1) {
		full = append(full, wholeHeader(i, large)...)
		fullWant = append(fullWant, whole(large))
	}

	for _, test := range []struct {
		name    string
		entries []entry
		want    []CodecHeader
	}{
		{"no streams", nil, []CodecHeader{}},
		{"none", []entry{headerPart(0, 0, "")}, []CodecHeader{{}}},
		{"one record", wholeHeader(0, binary), []CodecHeader{whole(binary)}},
		{
			"several records",
			[]entry{headerPart(0, 4, binary[:1]), headerPart(0, 4, binary[1:3]), headerPart(0, 4, binary[3:]), headerPart(1, 0, "")},
			[]CodecHeader{whole(binary), {}},
		},
		{"the largest", wholeHeader(0, large), []CodecHeader{whole(large)}},
		{
			"one byte too large, and then a small one",
			append([]entry{headerPart(0, most+1, "")}, wholeHeader(1, binary)...),
			[]CodecHeader{left(most + 1), whole(binary)},
		},
		{"the largest size", []entry{headerPart(0, 1<<31-1, "")}, []CodecHeader{left(1<<31 - 1)}},
		{
			"all that fit together",
			slices.Concat(full, wholeHeader(7, binary), []entry{headerPart(8, most, "")},
				wholeHeader(9, large[4:]), []entry{headerPart(10, 1, ""), headerPart(11, 0, "")}),
			slices.Concat(fullWant, []CodecHeader{whole(binary), left(most), whole(large[4:]), left(1), {}}),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRecords(wire.JobProbe, wire.FlagCodecHeaders)
			if err := addAll(r, append(test.entries, dataStreams(len(test.want))...)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.codecHeaders, test.want) {
				t.Errorf("got %s, want %s", sizes(r.codecHeaders), sizes(test.want))
			}
		})
	}
	t.Run("not asked for", func(t *testing.T) {
		r := newRecords(wire.JobProbe, wire.FlagTags)
		if err := addAll(r, dataStreams(1)); err != nil || r.codecHeaders != nil {
			t.Errorf("got %v and %v", r.codecHeaders, err)
		}
	})
}

// sizes describes codec headers without their bytes, of which there can be many.
func sizes(headers []CodecHeader) string {
	var b strings.Builder
	for _, h := range headers {
		fmt.Fprintf(&b, "[%d of %d, nil %t] ", len(h.Data), h.Size, h.Data == nil)
	}
	return b.String()
}

func TestCodecHeadersThatAreRefused(t *testing.T) {
	const most = wire.MaxCodecHeader
	begun := headerPart(0, 4, "ab")
	var full []entry
	for i := range uint32(wire.MaxCodecHeaders / most) {
		full = append(full, wholeHeader(i, strings.Repeat("x", most))...)
	}
	var many []entry
	for i := range uint32(wire.MaxStreams + 1) {
		many = append(many, headerPart(i, 0, ""))
	}
	for _, test := range []struct {
		name    string
		want    error
		entries []entry
	}{
		{"no answer for a stream", errCount, dataStreams(1)},
		{"an answer for one of two streams", errCount, append([]entry{headerPart(0, 0, "")}, dataStreams(2)...)},
		{"an answer too many", errCount, append([]entry{headerPart(0, 0, "")}, dataStreams(0)...)},
		{"a header that is not complete", errCount, append([]entry{begun}, dataStreams(1)...)},
		{"only headers", errOrder, []entry{headerPart(0, 0, "")}},
		{"a header after the file", errOrder, append(dataStreams(0), headerPart(0, 0, ""))},
		{"not the first stream", errOrder, []entry{headerPart(1, 0, "")}},
		{"the largest stream", errOrder, []entry{headerPart(1<<32-1, 0, "")}},
		{"a stream twice", errOrder, []entry{headerPart(0, 0, ""), headerPart(0, 0, "")}},
		{"more after a whole header", errOrder, []entry{headerPart(0, 1, "a"), headerPart(0, 1, "a")}},
		{"stream 256", errOrder, many},
		{"another stream inside of a header", errOrder, []entry{begun, headerPart(1, 4, "cd")}},
		{"another size inside of a header", errOrder, []entry{begun, headerPart(0, 5, "cd")}},
		{"no head", errContent, []entry{{wire.RecordCodecHeader, "\x00\x00\x00\x00\x00\x00\x00"}}},
		{"a size of 2^31", errContent, []entry{headerPart(0, 1<<31, "")}},
		{"a size of 2^32-1", errContent, []entry{headerPart(0, 1<<32-1, "a")}},
		{"bytes and a size of 0", errContent, []entry{headerPart(0, 0, "a")}},
		{"more bytes than the size", errContent, []entry{headerPart(0, 1, "ab")}},
		{"more bytes than are missing", errContent, []entry{begun, headerPart(0, 4, "cde")}},
		{"no bytes inside of a header", errContent, []entry{begun, headerPart(0, 4, "")}},
		{"one that fits is left out", errContent, []entry{headerPart(0, most, "")}},
		{"one that is too large", errContent, []entry{headerPart(0, most+1, "a")}},
		{"one that does not fit any more", errContent, append(full, headerPart(8, 1, "a"))},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := addAll(newRecords(wire.JobProbe, wire.FlagCodecHeaders), test.entries); err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
	t.Run("nobody asked", func(t *testing.T) {
		for _, r := range []*records{newRecords(wire.JobProbe, wire.FlagTags), newRecords(wire.JobPackets, 0)} {
			if err := addAll(r, []entry{headerPart(0, 0, "")}); err != errKind {
				t.Errorf("job %d: got %v", r.job, err)
			}
		}
	})
}

func TestPacketsThatAreRefused(t *testing.T) {
	base := entry{wire.RecordTimeBase, string(timeBase(2, 1, 25))}
	for _, test := range []struct {
		name    string
		want    error
		entries []entry
	}{
		{"nothing", nil, nil},
		{"a file", errKind, []entry{{wire.RecordFile, `{"format":"avi"}`}}},
		{"no time base", errOrder, []entry{{wire.RecordPackets, string(packet(0, 0, 0))}}},
		{"a time base of another stream", errOrder, []entry{base, {wire.RecordPackets, string(packet(1, 0, 0))}}},
		{"the largest stream", errOrder, []entry{base, {wire.RecordPackets, string(packet(1<<32-1, 0, 0))}}},
		{"two time bases", errOrder, []entry{base, base}},
		{"stream 256", errContent, []entry{{wire.RecordTimeBase, string(timeBase(256, 1, 25))}}},
		{"a time base of 0/25", errContent, []entry{{wire.RecordTimeBase, string(timeBase(0, 0, 25))}}},
		{"a time base of 1/-25", errContent, []entry{{wire.RecordTimeBase, string(timeBase(0, 1, -25))}}},
		{"half a packet", errContent, []entry{base, {wire.RecordPackets, string(packet(2, 0, 0)[:24])}}},
		{"an unknown flag", errContent, []entry{base, {wire.RecordPackets, string(packet(2, 8, 0))}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := addAll(newRecords(wire.JobPackets, 0), test.entries); err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
}

func TestKeyFrames(t *testing.T) {
	const most = math.MaxInt64 / 1000 / 2 // microseconds in half of the longest Duration
	r := newKeyFrameRecords(ptr(255), 100)
	err := addAll(r, []entry{
		keyFramesFrom(255, 1),
		keyFrames(keyFrame(-most, math.MinInt64+1, -1), keyFrame(most, math.MaxInt64, 99)),
		// Times may go back.
		keyFrames(keyFrame(1500, 3, 0), keyFrameIn(0, 0, 99, 98)),
	})
	want := &KeyFrames{Stream: 255, FromIndex: true, Frames: []KeyFrame{
		{Start: -most * time.Microsecond, Time: math.MinInt64 + 1, Position: -1, Fragment: -1},
		{Start: most * time.Microsecond, Time: math.MaxInt64, Position: 99, Fragment: -1},
		{Start: 1500 * time.Microsecond, Time: 3, Position: 0, Fragment: -1},
		{Position: 99, Fragment: 98},
	}}
	if err != nil || !reflect.DeepEqual(r.keyFrames, want) {
		t.Errorf("got %+v, %v", r.keyFrames, err)
	}
	// A film without a key frame is a result too.
	r = newKeyFrameRecords(nil, 100)
	if err := addAll(r, []entry{keyFramesFrom(3, 0)}); err != nil || !reflect.DeepEqual(r.keyFrames, &KeyFrames{Stream: 3}) {
		t.Errorf("got %+v, %v", r.keyFrames, err)
	}
}

func TestKeyFramesThatAreRefused(t *testing.T) {
	const most = math.MaxInt64 / 1000 / 2
	from, one := keyFramesFrom(2, 0), keyFrames(keyFrame(0, 0, 0))
	for _, test := range []struct {
		name    string
		want    error
		entries []entry
	}{
		{"nothing", errOrder, nil},
		{"a file", errKind, []entry{{wire.RecordFile, `{"format":"avi"}`}}},
		{"packets", errKind, []entry{from, {wire.RecordPackets, string(packet(2, 0, 0))}}},
		{"no origin", errOrder, []entry{one}},
		{"two origins", errOrder, []entry{from, from}},
		{"an origin after a key frame", errOrder, []entry{from, one, from}},
		{"half an origin", errContent, []entry{{from.kind, from.data[:4]}}},
		{"another stream", errContent, []entry{keyFramesFrom(1, 0)}},
		{"stream 256", errContent, []entry{keyFramesFrom(256, 0)}},
		{"an origin of 2", errContent, []entry{keyFramesFrom(2, 2)}},
		{"no key frame", errContent, []entry{from, keyFrames()}},
		{"half a key frame", errContent, []entry{from, {one.kind, one.data[:12]}}},
		{"one and a half", errContent, []entry{from, {one.kind, one.data + one.data[:12]}}},
		{"a time that is too late", errContent, []entry{from, keyFrames(keyFrame(most+1, 0, 0))}},
		{"a time that is too early", errContent, []entry{from, keyFrames(keyFrame(-most-1, 0, 0))}},
		{"an unknown time", errContent, []entry{from, keyFrames(keyFrame(0, math.MinInt64, 0))}},
		{"a position of -2", errContent, []entry{from, keyFrames(keyFrame(0, 0, -2))}},
		{"a position at the end", errContent, []entry{from, keyFrames(keyFrame(0, 0, 100))}},
		{"a fragment at -2", errContent, []entry{from, keyFrames(keyFrameIn(0, 0, 5, -2))}},
		{"a fragment behind its key frame", errContent, []entry{from, keyFrames(keyFrameIn(0, 0, 5, 6))}},
		{"a bad one after a good one", errContent, []entry{from, keyFrames(one.data, keyFrame(0, 0, 100))}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := addAll(newKeyFrameRecords(ptr(2), 100), test.entries); err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
	if err := newKeyFrameRecords(nil, 100).add(wire.RecordKeyFramesFrom, []byte(keyFramesFrom(256, 0).data)); err != errContent {
		t.Errorf("got %v for stream 256 when none was chosen", err)
	}
	for _, job := range []wire.Job{wire.JobProbe, wire.JobPackets} {
		if err := newRecords(job, 0).add(from.kind, []byte(from.data)); err != errKind {
			t.Errorf("job %d: got %v for key frames", job, err)
		}
	}
}

func TestWarnings(t *testing.T) {
	searched := 0
	w := warnings{known: func(string) bool { return true }}
	add := func(count int, prefix string) {
		for i := range count {
			w.add(16, fmt.Append(nil, "\x00", prefix, i))
		}
	}
	w.add(24, []byte("\x00same"))
	w.add(24, []byte("\x00same"))
	w.add(24, []byte("\x00same\n"))
	w.add(24, []byte("no zero byte"))
	w.add(23, []byte("\x00wrong level"))
	w.add(1<<8+24, []byte("\x00wrong level"))
	w.add(24, []byte("\x00line\nbreak"))
	w.add(24, []byte("\x00é"))
	w.add(24, []byte("\x00"+strings.Repeat("a", 201)))
	w.add(24, []byte("\x00"))
	if len(w.list) != 1 || w.list[0].Count != 3 || w.dropped != 7 {
		t.Fatalf("got %+v and %d dropped", w.list, w.dropped)
	}
	add(40, "other ")
	if len(w.list) != maxWarnings || w.dropped != 7+9 {
		t.Errorf("got %d and %d dropped", len(w.list), w.dropped)
	}
	// The module's own code has this name, which is not in its data.
	w = warnings{known: func(text string) bool { return text == "a text" }}
	w.add(24, []byte("mediabox\x00a text"))
	w.add(24, []byte("a text\x00mediabox"))
	if len(w.list) != 1 || w.list[0].Component != "mediabox" || w.dropped != 1 {
		t.Errorf("got %+v and %d dropped", w.list, w.dropped)
	}

	// A flood of unknown texts must not search the module each time.
	w = warnings{known: func(string) bool { searched++; return false }}
	searched = 0
	add(1000, "x")
	if len(w.list) != 0 || w.dropped != 1000 || searched > 2*maxWarningChecks {
		t.Errorf("got %d, %d dropped, %d searched", len(w.list), w.dropped, searched)
	}
}
