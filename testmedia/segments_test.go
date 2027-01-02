package testmedia

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// ffmpeg is the program that decodes what the segments are compared with, see
// ffmpeg.Dockerfile.
const ffmpeg = "/ffmpeg"

// shown is a picture or a packet: its time in milliseconds from the start of the file, and
// its checksum.
type shown struct {
	ms     float64
	hash   string
	hidden bool // by an edit list, as FFmpeg marks a packet
}

// film is a file that was made into segments.
type film struct {
	header   []byte
	tracks   mediabox.Tracks
	start    time.Duration
	keys     *mediabox.KeyFrames
	cuts     []int // the key frames where segments start, and the end
	segments [][]byte
	found    *differences
}

// isMP4 and isMatroska are the containers that segments are promised for.
func isMP4(facts *mediabox.Facts) bool      { return strings.HasPrefix(facts.Format, "mov") }
func isMatroska(facts *mediabox.Facts) bool { return strings.HasPrefix(facts.Format, "matroska") }

func sounds(facts *mediabox.Facts) []int {
	var found []int
	for _, s := range facts.Streams {
		if s.Kind == mediabox.KindAudio {
			found = append(found, s.Index)
		}
	}
	return found
}

// segmentLimits are the default ones without a limit for time, which depends on what else
// the computer does.
func segmentLimits(m medium) mediabox.Limits {
	limits := mediabox.DefaultSegmentLimits(m.size)
	limits.Work, limits.Total = 5*time.Minute, 10*time.Minute
	return limits
}

func writeHeader(t testing.TB, m medium, backend mediabox.Backend, tracks mediabox.Tracks) ([]byte, *mediabox.Part, mediabox.Report, error) {
	t.Helper()
	var w bytes.Buffer
	part, report, err := engine(t, backend).WriteHeader(t.Context(), m.open(t), &w, mediabox.HeaderOptions{Tracks: tracks})
	return w.Bytes(), part, report, err
}

func writeSegment(t testing.TB, m medium, backend mediabox.Backend, options mediabox.SegmentOptions) ([]byte, *mediabox.Part, mediabox.Report, error) {
	t.Helper()
	options.Limits = segmentLimits(m)
	var w bytes.Buffer
	part, report, err := engine(t, backend).WriteSegment(t.Context(), m.open(t), &w, options)
	return w.Bytes(), part, report, err
}

// cutEvery returns the key frames that are at least this far apart, and the end. No segment
// can start at one with the time of the one before it. None should at one that an edit list hides
// behind the end of the film.
func cutEvery(keys *mediabox.KeyFrames, distance time.Duration, facts *mediabox.Facts) []int {
	behind := time.Duration(math.MaxInt64)
	if end := facts.Streams[keys.Stream].End; end != nil && isMP4(facts) {
		behind = *end - time.Second/10
	}
	cuts := []int{0}
	for i, k := range keys.Frames {
		if i > 0 && k.Start < behind && k.Time != keys.Frames[i-1].Time && k.Start-keys.Frames[cuts[len(cuts)-1]].Start >= distance {
			cuts = append(cuts, i)
		}
	}
	return append(cuts, len(keys.Frames))
}

// cutsOf returns the key frames at which the tests cut a file, which are fewer if it is long.
func cutsOf(m medium, keys *mediabox.KeyFrames, facts *mediabox.Facts) []int {
	distance := 4 * time.Second
	if m.group == "segments" {
		distance = 0 // at every key frame
	}
	if last := keys.Frames[len(keys.Frames)-1].Start; last > 10*time.Minute {
		distance = last / 50
	}
	return cutEvery(keys, distance, facts)
}

// makeSegments makes all segments of a file in random order, each in a run of its own.
// It returns nil if the file has no film that can be stored.
func makeSegments(t *testing.T, m medium, facts *mediabox.Facts) *film {
	t.Helper()
	f := &film{found: &differences{}}
	want := mediabox.Tracks{Sound: sounds(facts)}
	header, part, report, err := writeHeader(t, m, mediabox.Native, want)
	if len(films(facts)) == 0 {
		if report.Reason != mediabox.ReasonNoStream {
			t.Errorf("without a film: %v, %+v", err, report)
		}
		return nil
	}
	if err != nil {
		f.found.add("header", string(report.Reason))
		return f
	}
	f.header, f.tracks, f.start = header, part.Tracks, part.Start
	for _, stream := range want.Sound {
		if !slices.Contains(f.tracks.Sound, stream) {
			f.found.add("sound "+strconv.Itoa(stream), "left out")
		}
	}
	f.keys, _ = keyFrames(t, m, mediabox.Native, nil)
	if len(f.keys.Frames) == 0 {
		f.found.add("header", "no key frame")
		return f
	}
	f.cuts = cutsOf(m, f.keys, facts)
	f.segments = make([][]byte, len(f.cuts)-1)
	seed := rand.Uint64()
	refused, bytes, memory := 0, int64(0), int64(0)
	failed := map[mediabox.Reason][]int{}
	for _, i := range rand.New(rand.NewPCG(seed, 0)).Perm(len(f.segments)) {
		data, part, report, err := writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{
			Tracks: f.tracks, Keys: f.keys, From: f.cuts[i], To: f.cuts[i+1],
		})
		if err != nil {
			failed[report.Reason] = append(failed[report.Reason], i)
			continue
		}
		if !reflect.DeepEqual(part.Tracks, f.tracks) || part.Start != f.start {
			t.Errorf("segment %d has the tracks %+v from %v, and the header %+v from %v", i, part.Tracks, part.Start, f.tracks, f.start)
		}
		if part.Cut {
			f.found.add(fmt.Sprintf("segment %d", i), "cut short")
		}
		f.segments[i] = data
		refused, bytes, memory = refused+part.Refused, bytes+report.ReadBytes, max(memory, report.PeakMemory)
	}
	for reason, which := range failed {
		slices.Sort(which)
		f.found.add("segments", fmt.Sprintf("%v of %d fail: %s", which, len(f.segments), reason))
	}
	if refused > 0 {
		f.found.add("segments", fmt.Sprintf("%d packets refused", refused))
	}
	t.Logf("%d segments in random order (seed %d), %d bytes read of %d, at most %d KiB of memory",
		len(f.segments), seed, bytes, m.size, memory>>10)
	return f
}

// file writes the header and some segments into a file of a folder in memory.
func (f *film) file(t *testing.T, segments ...[]byte) medium {
	t.Helper()
	m := medium{name: "joined.mp4", path: filepath.Join(t.TempDir(), "joined.mp4")}
	data := slices.Concat(append([][]byte{f.header}, segments...)...)
	m.size = int64(len(data))
	if err := os.WriteFile(m.path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

// pictures decodes a stream with native FFmpeg. The origin is the start of the file.
func pictures(t testing.TB, m medium, stream int, origin time.Duration) []shown {
	t.Helper()
	if _, err := os.Stat(ffmpeg); err != nil {
		t.Skip("there is no ffmpeg here, run: mise run test:media")
	}
	command := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-nostdin", "-threads", "1",
		"-flags", "+bitexact", "-idct", "simple", "-noautorotate", "-fflags", "+genpts", "-copyts",
		"-i", m.path, "-map", "0:"+strconv.Itoa(stream), "-fps_mode", "passthrough",
		"-enc_time_base", "1:90000", "-f", "framemd5", "-")
	var complaints bytes.Buffer
	command.Stderr = &complaints
	out, err := command.Output()
	if err != nil {
		t.Logf("ffmpeg: %v: %.200s", err, complaints.String())
	}
	if !bytes.Contains(out, []byte("\n0,")) {
		t.Errorf("ffmpeg decodes no picture of %s: %.200s", m.name, complaints.String())
	}
	var found []shown
	for line := range strings.Lines(string(out)) {
		row := strings.Split(strings.TrimSpace(line), ",")
		if strings.HasPrefix(line, "#") || len(row) < 6 {
			continue
		}
		at, err := strconv.ParseInt(strings.TrimSpace(row[2]), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, shown{ms: float64(at)/90 - milliseconds(origin), hash: strings.TrimSpace(row[5])})
	}
	return found
}

func milliseconds(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// timeless is the time of a packet for which the file has none.
const timeless = -1e9

// packetsOf returns the packets of each stream that native FFmpeg reads.
func packetsOf(t testing.TB, m medium, facts *mediabox.Facts) map[int][]shown {
	t.Helper()
	origin := time.Duration(0)
	if facts.Start != nil {
		origin = *facts.Start
	}
	found := map[int][]shown{}
	for _, p := range ask(t, m, "-show_data_hash", "MD5", "-show_entries", "packet=stream_index,pts,dts,flags,data_hash").Packets {
		at := p.PTS
		if at == nil {
			at = p.DTS
		}
		s := shown{ms: timeless, hash: strings.ToLower(strings.TrimPrefix(p.Hash, "MD5:")), hidden: strings.Contains(p.Flags, "D")}
		if base := facts.Streams[p.Stream].TimeBase; at != nil {
			s.ms = float64(*at)*1000*float64(base.Num)/float64(base.Den) - milliseconds(origin)
		}
		found[p.Stream] = append(found[p.Stream], s)
	}
	return found
}

// compare says what is missing, what was added, and how far the times are off. Packets
// with the same content are taken in their order.
func compare(want, got []shown) []string {
	places := map[string][]float64{}
	for _, s := range want {
		places[s.hash] = append(places[s.hash], s.ms)
	}
	added, moved, most := 0, 0, 0.0
	for _, s := range got {
		at := places[s.hash]
		if len(at) == 0 {
			added++
			continue
		}
		places[s.hash] = at[1:]
		// The times are those that the file has, and only rounded to the unit of the track.
		if off := s.ms - at[0]; at[0] != timeless && max(off, -off) > 0.1 {
			if moved++; max(off, -off) > max(most, -most) {
				most = off
			}
		}
	}
	missing := len(want) + added - len(got)
	var found []string
	if missing > 0 {
		found = append(found, fmt.Sprintf("%d of %d missing", missing, len(want)))
	}
	if added > 0 {
		found = append(found, fmt.Sprintf("%d added", added))
	}
	if moved > 0 {
		found = append(found, fmt.Sprintf("%d moved, by at most %.1f ms", moved, most))
	}
	return found
}

// seen leaves out the pictures that the original hides at the start. They are there for the decoder, within
// the first millisecond or 4 microseconds for each, and the first one that is not hidden comes a millisecond
// after that.
func seen(all, original []shown) []shown {
	first := math.Inf(1)
	for _, s := range original {
		if !s.hidden {
			first = min(first, s.ms)
		}
	}
	hidden := 0
	for _, s := range original {
		if s.hidden && s.ms < first {
			hidden++
		}
	}
	span := max(1, 0.004*float64(hidden))
	after := func(s shown) bool { return math.Abs(s.ms-first-span-1) < 0.02 }
	if hidden == 0 || !slices.ContainsFunc(all, after) {
		return all
	}
	var left []shown
	for _, s := range all {
		if s.ms > first-0.01 && s.ms < first+span+0.01 {
			continue
		}
		if after(s) {
			s.ms = first
		}
		left = append(left, s)
	}
	return left
}

// heard leaves out the packets of sound of which less than half is heard, because they begin before the start
// of the file. Firefox loses pictures if one of them is there.
func heard(original []shown) []shown {
	first := 0
	for first+1 < len(original) && original[first].ms != timeless && original[first+1].ms != timeless &&
		original[first].ms+original[first+1].ms < -0.01 {
		first++
	}
	return original[first:]
}

// among returns the pictures that are shown at the times of those in a segment.
func (t *track) among(all []shown, segment int) []shown {
	var times []float64
	for _, s := range t.samples {
		if s.segment == segment {
			times = append(times, t.ms(s.shown))
		}
	}
	slices.Sort(times)
	return slices.DeleteFunc(slices.Clone(all), func(s shown) bool {
		at, _ := slices.BinarySearch(times, s.ms-1.1)
		return at == len(times) || times[at] > s.ms+1.1
	})
}

// differences collects what is not as in the original.
type differences struct{ rows [][2]string }

func (d *differences) add(what string, found ...string) {
	if len(found) > 0 {
		d.rows = append(d.rows, [2]string{what, strings.Join(found, ", ")})
	}
}

// wantExplained fails for each difference that segments.txt does not explain, and for each
// line there that is not needed any more.
func (d *differences) wantExplained(t *testing.T, name string) {
	t.Helper()
	rows := slices.Clone(d.rows)
	for _, row := range table(t, "segments.txt", 4) {
		if row[0] != name {
			continue
		}
		at := slices.Index(rows, [2]string{row[1], row[2]})
		if at < 0 {
			t.Errorf("segments.txt has this, but it is not so: %s: %s", row[1], row[2])
			continue
		}
		rows = slices.Delete(rows, at, at+1)
	}
	for _, row := range rows {
		t.Errorf("not explained: %s | %s | %s |", name, row[0], row[1])
	}
}

// Segments that were made on their own, in any order, have every picture and every packet
// of the sound of the original at its time. That is so when they are joined behind the
// header, and when a player begins with a later one.
func TestSegments(t *testing.T) {
	each(t, media(t, "small", "files", "long", "keys", "segments", "public"), func(t *testing.T, m medium) {
		probed, _ := probe(t, m, mediabox.Native)
		facts := &probed.Facts
		if !isMP4(facts) && !isMatroska(facts) {
			t.Skip("segments are only promised for MP4 and Matroska")
		}
		f := makeSegments(t, m, facts)
		if f == nil {
			return
		}
		// Native FFmpeg cannot open these, so there is nothing to compare with.
		opens := !slices.Contains([]string{"fragments-cut-off-in-a-head.mp4", "fragments-damaged-head-hidden.mp4"}, m.name)
		if opens && slices.ContainsFunc(f.segments, func(data []byte) bool { return len(data) > 0 }) {
			f.compare(t, m, facts)
		}
		f.found.wantExplained(t, m.name)
	})
}

// canDecode says if the decoded pictures are compared, and not only the packets. Native
// FFmpeg decodes AV1 only with a library that it does not have here, and it needs minutes
// for hours of pictures or many large ones.
func canDecode(s mediabox.Stream, count int) bool {
	return s.Codec != "av1" && count < 100_000 && count*s.Video.Width*s.Video.Height < 1<<30
}

// checkPlaces compares the time at which each segment begins with its place in a playlist. If they
// differ, a player that begins in the middle moves the film. In Matroska, a picture is decoded up to
// its delay before the time of the list.
func (f *film) checkPlaces(t *testing.T, tr *track, delayed bool) {
	t.Helper()
	last := 0
	// Hidden pictures at the start are closer together than in the file, but the first one is at 0. There
	// can be others before the first key frame, which are left out.
	begins, listed := tr.ms(tr.samples[0].decoded), milliseconds(f.keys.Frames[0].Start-f.start)
	if f.start < 0 && begins != 0 && math.Abs(begins-listed) > 0.1 {
		t.Errorf("the film begins at %.3f ms, and its first key frame is at %.3f ms", begins, listed)
	}
	for _, s := range tr.samples {
		if s.segment == last {
			continue
		}
		last = s.segment
		off := tr.ms(s.decoded) - milliseconds(f.keys.Frames[f.cuts[last]].Start-f.start)
		if off > 1.1 || off < -1.1 && !delayed || off < -500 {
			f.found.add(fmt.Sprintf("segment %d", last), fmt.Sprintf("begins %.0f ms behind its place in a playlist", off))
		}
	}
}

func (f *film) compare(t *testing.T, m medium, facts *mediabox.Facts) {
	t.Helper()
	all := readHeader(t, f.header)
	for i, data := range f.segments {
		all.add(i, data)
	}
	origin := time.Duration(0)
	if facts.Start != nil {
		origin = *facts.Start
	}
	stream := *f.tracks.Film
	f.checkPlaces(t, all.tracks[uint32(stream+1)], isMatroska(facts))
	original := packetsOf(t, m, facts)
	whole := f.file(t, f.segments...)
	decode := canDecode(facts.Streams[stream], len(original[stream]))
	place := 0 // of the film in the joined file
	for _, sound := range f.tracks.Sound {
		if sound < stream {
			place++
		}
	}
	var right []shown
	if decode {
		right = pictures(t, m, stream, origin)
		f.found.add("pictures", compare(right, seen(pictures(t, whole, place, 0), original[stream]))...)
	} else {
		right = slices.DeleteFunc(slices.Clone(original[stream]), func(s shown) bool { return s.hidden && isMP4(facts) })
		f.found.add("pictures", compare(right, seen(all.tracks[uint32(stream+1)].shown(), original[stream]))...)
	}
	for id, tr := range all.tracks {
		name := "pictures"
		if int(id) != stream+1 {
			name = fmt.Sprintf("sound %d", id-1)
			want := original[int(id-1)]
			if isMP4(facts) || isMatroska(facts) {
				want = heard(want)
			}
			f.found.add(name, compare(want, tr.shown())...)
		}
		f.found.add(name+", times of decoding", tr.uneven()...)
		// That of MP4 can be long, because of its own edit list.
		if isMatroska(facts) && tr.ms(tr.hidden) > 1000 {
			f.found.add(name, "the edit list starts at "+about(tr.ms(tr.hidden)))
		}
	}
	f.describes(t, facts, whole, "description")
	// A player decides with the header alone what it can show.
	f.describes(t, facts, f.file(t), "header")
	if !decode {
		return
	}
	// The second and the last one, as when a player jumps.
	for _, i := range slices.Compact([]int{min(1, len(f.segments)-1), len(f.segments) - 1}) {
		if i < 1 || len(f.segments[i]) == 0 {
			continue
		}
		got := seen(pictures(t, f.file(t, f.segments[i]), place, 0), original[stream])
		f.found.add(fmt.Sprintf("segment %d alone", i), compare(all.tracks[uint32(stream+1)].among(right, i), got)...)
	}
}

func (t *track) shown() []shown {
	var found []shown
	for _, s := range t.samples {
		found = append(found, shown{ms: t.ms(s.shown), hash: s.hash})
	}
	return found
}

// inHeader are the facts that FFmpeg finds without any packet.
var inHeader = []string{
	"codec", "width", "height", "sampleaspectratio", "rotation", "range", "matrix", "primaries", "transfer",
	"mastering", "light", "dolbyvision", "samplerate", "channels",
}

// describes compares the facts of a file that was made with those of the original, such as
// the colours and the size of the picture.
func (f *film) describes(t *testing.T, facts *mediabox.Facts, made medium, what string) {
	t.Helper()
	probed, _ := probe(t, made, mediabox.Native)
	numbers := append([]int{*f.tracks.Film}, f.tracks.Sound...)
	slices.Sort(numbers)
	if len(numbers) != len(probed.Facts.Streams) {
		t.Errorf("the segments have %d streams, and not %d", len(probed.Facts.Streams), len(numbers))
		return
	}
	for i, number := range numbers {
		want, got := facts.Streams[number], probed.Facts.Streams[i]
		name := what + " of " + strconv.Itoa(number)
		one, other := factsText(want), factsText(got)
		keys := make([]string, 0, len(one))
		for key := range one {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, cmp.Compare)
		for _, key := range keys {
			switch {
			case key == "framerate": // MP4 only has the times of the pictures, which are compared
				continue
			case key == "range" && one[key] == "tv" && other[key] == "": // which means the same
				continue
			case key == "profile" && other[key] == "": // FFmpeg only finds that of AAC in a packet
				continue
			case what == "header" && !slices.Contains(inHeader, key):
				continue
			}
			if one[key] != other[key] {
				f.found.add(name, fmt.Sprintf("%s is %s and not %s", key, cmp.Or(other[key], "unknown"), cmp.Or(one[key], "unknown")))
			}
		}
	}
}

// factsText has what a header says about a stream.
func factsText(s mediabox.Stream) map[string]string {
	text := map[string]string{"codec": s.Codec, "profile": s.Profile}
	if s.Level != nil {
		text["level"] = strconv.Itoa(*s.Level)
	}
	structs := []any{s.Video, s.Audio}
	for _, v := range structs {
		value := reflect.ValueOf(v)
		if value.IsNil() {
			continue
		}
		value = value.Elem()
		for i := range value.NumField() {
			field := value.Field(i)
			if field.Kind() == reflect.Pointer && !field.IsNil() {
				field = field.Elem()
			}
			text[strings.ToLower(value.Type().Field(i).Name)] = fmt.Sprintf("%+v", field.Interface())
		}
	}
	return text
}
