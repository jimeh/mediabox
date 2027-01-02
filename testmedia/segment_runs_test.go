package testmedia

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// everySound asks for all streams that a file can have, and those that are no sound are
// left out.
var everySound = func() mediabox.Tracks {
	var all mediabox.Tracks
	for i := range 256 {
		all.Sound = append(all.Sound, i)
	}
	return all
}()

// Both runners write the same bytes, and a second run does, too.
func TestSegmentsOfBothRunners(t *testing.T) {
	each(t, media(t, "small", "files", "keys", "segments", "public"), func(t *testing.T, m medium) {
		probed, _ := probe(t, m, mediabox.Native)
		if m.size > 30<<20 || len(films(&probed.Facts)) == 0 {
			t.Skip("it is large, or has no film")
		}
		header, part, report, err := writeHeader(t, m, mediabox.Native, everySound)
		again, partAgain, reportAgain, errAgain := writeHeader(t, m, mediabox.Wazero, everySound)
		wantSame(t, "header", header, again, part, partAgain, report, reportAgain)
		if err != nil || errAgain != nil {
			if !isMP4(&probed.Facts) && !isMatroska(&probed.Facts) {
				return // segments are not promised for it
			}
			if report.Reason == mediabox.ReasonUnsupported && reportAgain.Reason == report.Reason {
				return // TestSegments knows these files
			}
			t.Fatalf("there is no header: %v, and with wazero %v", err, errAgain)
		}
		// Every sound with the film, the film alone and every sound without the film.
		choices := []mediabox.Tracks{part.Tracks}
		if sound := part.Tracks.Sound; len(sound) > 0 {
			choices = append(choices, mediabox.Tracks{Film: part.Tracks.Film}, mediabox.Tracks{Film: part.Tracks.Film, NoFilm: true, Sound: sound})
		}
		for _, tracks := range choices[1:] {
			header, part, report, _ := writeHeader(t, m, mediabox.Native, tracks)
			again, partAgain, reportAgain, _ := writeHeader(t, m, mediabox.Wazero, tracks)
			wantSame(t, "header", header, again, part, partAgain, report, reportAgain)
		}
		keys, _ := keyFrames(t, m, mediabox.Native, nil)
		count := len(keys.Frames)
		if count == 0 {
			return
		}
		for _, from := range slices.Compact([]int{0, count / 2, count - 1}) {
			for i, tracks := range choices {
				if i > 0 && from != count/2 {
					continue // one segment is enough for these
				}
				options := mediabox.SegmentOptions{Tracks: tracks, Keys: keys, From: from, To: min(from+2, count)}
				segment, part, report, _ := writeSegment(t, m, mediabox.Native, options)
				again, partAgain, reportAgain, _ := writeSegment(t, m, mediabox.Wazero, options)
				wantSame(t, "segment", segment, again, part, partAgain, report, reportAgain)
				if third, _, _, _ := writeSegment(t, m, mediabox.Native, options); !bytes.Equal(segment, third) {
					t.Errorf("the segment from %d with %+v has other bytes when it is made again", from, tracks)
				}
			}
		}
	})
}

func wantSame(t *testing.T, what string, data, again []byte, part, partAgain *mediabox.Part, report, reportAgain mediabox.Report) {
	t.Helper()
	if !bytes.Equal(data, again) {
		t.Errorf("%s: the runners write different bytes, %d and %d", what, len(data), len(again))
	}
	if !reflect.DeepEqual(part, partAgain) {
		t.Errorf("%s: the parts differ: %+v and %+v", what, part, partAgain)
	}
	if a, b := comparable(report), comparable(reportAgain); !reflect.DeepEqual(a, b) {
		t.Errorf("%s: the reports differ:\nnative %+v\nwazero %+v", what, a, b)
	}
}

// reads notes what a run reads.
type reads struct {
	mu     sync.Mutex
	ranges [][2]int64
}

func (r *reads) of(source mediabox.Source) mediabox.Source {
	readAt := source.ReadAt
	source.ReadAt = func(ctx context.Context, b []byte, offset int64) (int, error) {
		r.mu.Lock()
		r.ranges = append(r.ranges, [2]int64{offset, offset + int64(len(b))})
		r.mu.Unlock()
		return readAt(ctx, b, offset)
	}
	return source
}

// twice returns how many bytes were read more than once.
func (r *reads) twice() int64 {
	sorted := slices.Clone(r.ranges)
	slices.SortFunc(sorted, func(a, b [2]int64) int { return int(a[0] - b[0]) })
	end, twice := int64(0), int64(0)
	for _, x := range sorted {
		twice += max(0, min(end, x[1])-x[0])
		end = max(end, x[1])
	}
	return twice
}

// again returns how many requests began at bytes that were read before. Bytes that are only read
// twice at the end of a request cost no more requests.
func (r *reads) again() int {
	count := 0
	for i, x := range r.ranges {
		if slices.ContainsFunc(r.ranges[:i], func(y [2]int64) bool { return y[0] <= x[0] && x[0] < y[1] }) {
			count++
		}
	}
	return count
}

// A segment in the middle of two hours needs its own part of the file, and little more.
func TestSegmentReadsLittle(t *testing.T) {
	const request = 256 << 10
	for _, c := range []struct {
		group, name string
		// What is read besides the segment, with up to 1 s before and 4 s after it.
		requests, bytes int64
	}{
		{"long", "fragments.mp4", 3, 1 << 20},
		{"long", "fragments-with-index.mp4", 3, 1 << 20},
		{"long", "fragments-with-index-in-front.mp4", 3, 1 << 20},
		{"long", "long-matroska.mkv", 3, 1 << 20},
		// Its table has each picture and each packet of sound, and FFmpeg needs all of it. To
		// see that it has one, the module looks at a few places before FFmpeg does.
		{"long", "long-mp4.mp4", 32, 7 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := find(t, c.group, c.name)
			keys, _ := keyFrames(t, m, mediabox.Native, nil)
			from := len(keys.Frames) / 2
			to := from + 1
			for keys.Frames[to].Start-keys.Frames[from].Start < 20*time.Second {
				to++
			}
			early, late := from, to
			for keys.Frames[from].Start-keys.Frames[early].Start < time.Second {
				early--
			}
			for keys.Frames[late].Start-keys.Frames[to].Start < 4*time.Second {
				late++
			}
			span := keys.Frames[late].Position - keys.Frames[early].Position
			var seen reads
			_, report, err := engine(t, mediabox.Native).WriteSegment(t.Context(), seen.of(m.open(t)), io.Discard,
				mediabox.SegmentOptions{Tracks: everySound, Keys: keys, From: from, To: to})
			if err != nil {
				t.Fatalf("%v, %+v", err, report)
			}
			t.Logf("%d bytes in %d requests for a range of %d bytes, %d read twice", report.ReadBytes, report.Requests, span, seen.twice())
			if most := span + c.bytes; report.ReadBytes > most {
				t.Errorf("it read %d bytes, and should need at most %d", report.ReadBytes, most)
			}
			if most := (span+request-1)/request + c.requests; report.Requests > most {
				t.Errorf("it made %d requests, and should need at most %d", report.Requests, most)
			}
			if twice := seen.twice(); twice > 0 {
				t.Errorf("%d bytes were read twice", twice)
			}
		})
	}
}

// One sound has no more packets. A segment waits 30 s for it, and not up to the end of the file.
func TestSegmentWhoseSoundHasEnded(t *testing.T) {
	m := find(t, "segments", "sound-stored-very-late-and-ends.mkv")
	keys, _ := keyFrames(t, m, mediabox.Native, nil)
	at := func(start time.Duration) int {
		return slices.IndexFunc(keys.Frames, func(k mediabox.KeyFrame) bool { return k.Start >= start })
	}
	from, to, behind := at(30*time.Second), at(36*time.Second), at(69*time.Second)
	if from < 0 || to < 0 || behind < 0 {
		t.Fatalf("the film has only %d key frames", len(keys.Frames))
	}
	var seen reads
	_, report, err := engine(t, mediabox.Native).WriteSegment(t.Context(), seen.of(m.open(t)), io.Discard,
		mediabox.SegmentOptions{Tracks: everySound, Keys: keys, From: from, To: to})
	if err != nil {
		t.Fatalf("%v, %+v", err, report)
	}
	end := int64(0)
	for _, x := range seen.ranges {
		end = max(end, x[1])
	}
	if most := keys.Frames[behind].Position + 256<<10; end > most {
		t.Errorf("it read up to %d of %d bytes, and should need at most %d", end, m.size, most)
	}
}

// The pictures and each sound of a fragment are in places of their own, and no segment reads
// any of it twice.
func TestSegmentReadsNothingTwice(t *testing.T) {
	check := func(t *testing.T, tracks int64, seen *reads, report mediabox.Report, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%v, %+v", err, report)
		}
		if again := seen.again(); again > 0 {
			t.Errorf("%d of %d requests began at bytes that were read before", again, report.Requests)
		}
		// The module forgets what nobody needs, and with many tracks one read can go on into that.
		end := int64(0)
		if tracks > 16 {
			end = 256 << 10
		}
		if twice := seen.twice(); twice > end {
			t.Errorf("%d bytes of %d were read twice, in %d requests", twice, report.ReadBytes, report.Requests)
		}
		if most := report.ReadBytes/(128<<10) + 10 + tracks; report.Requests > most {
			t.Errorf("%d requests for %d bytes, and should need at most %d", report.Requests, report.ReadBytes, most)
		}
	}
	for _, c := range []struct {
		group, name string
		tracks      int64
	}{
		{"files", "mp4-sound-stored-far-away.mp4", 2},
		{"segments", "hevc-eac3-fragments.mp4", 2},
		{"segments", "fragments-short-then-long.mp4", 3},
		{"segments", "fragments-with-many-key-frames.mp4", 3},
		{"segments", "fragments-with-many-tracks.mp4", 31},
		{"segments", "fragments-with-long-sizes.mp4", 2},
		{"segments", "many-large-tables.mp4", 19},
		{"segments", "h264-444-old-x264-short-groups.mkv", 2}, // is opened twice
	} {
		for name, tracks := range map[string]mediabox.Tracks{"every sound": everySound, "one sound": {Sound: []int{1}}} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				m := find(t, c.group, c.name)
				t.Run("header", func(t *testing.T) {
					var seen reads
					_, report, err := engine(t, mediabox.Native).WriteHeader(t.Context(), seen.of(m.open(t)), io.Discard,
						mediabox.HeaderOptions{Tracks: tracks})
					check(t, c.tracks, &seen, report, err)
				})
				keys, _ := keyFrames(t, m, mediabox.Native, nil)
				for from := range keys.Frames {
					for to := from + 1; to <= len(keys.Frames); to++ {
						t.Run(fmt.Sprintf("from %d to %d", from, to), func(t *testing.T) {
							var seen reads
							_, report, err := engine(t, mediabox.Native).WriteSegment(t.Context(), seen.of(m.open(t)), io.Discard,
								mediabox.SegmentOptions{Tracks: tracks, Keys: keys, From: from, To: to})
							check(t, c.tracks, &seen, report, err)
						})
					}
				}
			})
		}
	}
}

// The list has two of its times twice. Each segment has the picture from its own place, and
// not one from before with the same time.
func TestSegmentsWhoseTimeComesAgain(t *testing.T) {
	m := find(t, "segments", "time-comes-again.mkv")
	keys, _ := keyFrames(t, m, mediabox.Native, nil)
	if len(keys.Frames) != 6 {
		t.Fatalf("there are %d key frames", len(keys.Frames))
	}
	var pictures [][]byte
	for from := range keys.Frames {
		segment, _, _, err := writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{Keys: keys, From: from, To: from + 1})
		_, picture, found := bytes.Cut(segment, []byte("mdat"))
		if err != nil || !found {
			t.Fatalf("segment %d: %v, %d bytes", from, err, len(segment))
		}
		for before, other := range pictures {
			if bytes.Contains(picture, other) {
				t.Errorf("segment %d has the picture of segment %d", from, before)
			}
		}
		pictures = append(pictures, picture)
	}
}

// The film has the names and the boxes that players look for.
func TestHeaderOfFilm(t *testing.T) {
	for _, c := range []struct {
		name string
		want []string
	}{
		{"h264-open-groups.mkv", []string{"avc1", "avcC"}},
		{"hevc-eac3.mkv", []string{"hvc1", "hvcC"}},
		{"dolby-vision-two-layers.mkv", []string{"hvc1", "hvcC", "mdcv", "clli"}}, // is played as HDR10
		{"av1-opus.mkv", []string{"av01", "av1C"}},
		{"vp9-vorbis.webm", []string{"vp09", "vpcC"}},
	} {
		header, _, _, err := writeHeader(t, find(t, "segments", c.name), mediabox.Native, mediabox.Tracks{})
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, kind := range []string{"avc1", "avcC", "hvc1", "hev1", "hvcC", "dvh1", "dvcC", "dvvC", "hvcE", "av01", "av1C", "vp09", "vpcC", "mdcv", "clli"} {
			if bytes.Contains(header, []byte(kind)) {
				found = append(found, kind)
			}
		}
		slices.Sort(c.want)
		slices.Sort(found)
		if !slices.Equal(found, c.want) {
			t.Errorf("%s: the header has %v, want %v", c.name, found, c.want)
		}
	}
}

// The last segment of a file that ends too early says so, wherever that is.
func TestSegmentOfAFileThatWasCut(t *testing.T) {
	for _, c := range []struct{ group, name string }{
		{"long", "fragments-start-late.mp4"},
		{"segments", "hevc-eac3-fragments.mp4"},
		{"segments", "fragments-with-many-key-frames.mp4"}, // is cut off in its sound
		{"segments", "fragments-with-long-sizes.mp4"},
		{"segments", "hevc-eac3.mkv"},
		{"segments", "vp9-vorbis.webm"},
		{"keys", "mp4-cut-off-behind-the-keys.mp4"}, // already ends early
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := find(t, c.group, c.name)
			data, err := os.ReadFile(m.path)
			if err != nil {
				t.Fatal(err)
			}
			size := int64(len(data))
			last := func(size int64) bool {
				source := mediabox.FromReaderAt(bytes.NewReader(data[:size]), size)
				source.Extension = filepath.Ext(m.name)
				e := engine(t, mediabox.Native)
				keys, _, err := e.KeyFrames(t.Context(), source, mediabox.KeyFrameOptions{})
				if err != nil && (keys == nil || len(keys.Frames) == 0) {
					t.Fatal(err)
				}
				count := len(keys.Frames)
				options := mediabox.SegmentOptions{Tracks: everySound, Keys: keys, From: count - 1, To: count}
				part, report, err := e.WriteSegment(t.Context(), source, io.Discard, options)
				if report.Reason == mediabox.ReasonInvalid {
					options.Tracks = mediabox.Tracks{}
					if _, _, err := e.WriteSegment(t.Context(), source, io.Discard, options); err == nil {
						t.Errorf("%d bytes: there is no segment, but one without sound", size)
					}
					return true // not even its first picture is there
				}
				if err != nil {
					t.Fatalf("%d bytes: %v, %+v", size, err, report)
				}
				// Without the film, it is still the film that says where the segment should end.
				for _, sound := range part.Tracks.Sound {
					options.Tracks = mediabox.Tracks{Sound: []int{sound}}
					with, _, err := e.WriteSegment(t.Context(), source, io.Discard, options)
					options.Tracks.NoFilm = true
					without, _, errWithout := e.WriteSegment(t.Context(), source, io.Discard, options)
					if err != nil || errWithout != nil {
						t.Fatalf("%d bytes: %v, and without the film %v", size, err, errWithout)
					}
					if with.Cut != without.Cut {
						t.Errorf("%d bytes: Cut is %v, and without the film %v", size, with.Cut, without.Cut)
					}
				}
				return part.Cut
			}
			if whole := last(size); whole != (c.group == "keys") {
				t.Errorf("the file as it is: Cut is %v", whole)
			}
			// The index at the end of Matroska is not missed.
			for i := range int64(12) {
				if at := size - 1 - (i+1)*size/40; !last(at) {
					t.Errorf("cut off at %d of %d: Cut is not set", at, size)
				}
			}
		})
	}
}

// A large segment does not stay in the memory, also if a track has no packet in it from
// which FFmpeg could make its description.
func TestSegmentMemory(t *testing.T) {
	for _, c := range []struct {
		group, name  string
		from, sounds int
	}{
		{"files", "large-segment.mkv", 0, 1},
		{"segments", "sound-ends-early.mkv", 1, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := find(t, c.group, c.name)
			keys, _ := keyFrames(t, m, mediabox.Native, nil)
			_, header, _, err := writeHeader(t, m, mediabox.Native, everySound)
			if err != nil {
				t.Fatal(err)
			}
			data, part, report, err := writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{
				Tracks: header.Tracks, Keys: keys, From: c.from, To: len(keys.Frames),
			})
			if err != nil {
				t.Fatalf("%v, %+v", err, report)
			}
			t.Logf("%d MiB with %d tracks of sound in %d MiB of memory", len(data)>>20, len(part.Tracks.Sound), report.PeakMemory>>20)
			if len(part.Tracks.Sound) != c.sounds {
				t.Errorf("the part has the sound %v", part.Tracks.Sound)
			}
			if len(data) < 60<<20 {
				t.Fatalf("the segment has only %d bytes", len(data))
			}
			if report.PeakMemory > 48<<20 {
				t.Errorf("it needed %d bytes of memory", report.PeakMemory)
			}
		})
	}
}

// The list of key frames comes back from the caller. One of another file, or with any
// numbers, gives an error or a wrong segment within the limits.
func TestSegmentWithOtherKeys(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	var lists []*mediabox.KeyFrames
	files := []medium{
		find(t, "long", "fragments-start-late.mp4"), find(t, "files", "chapter-listed-late.mkv"),
		find(t, "segments", "hevc-eac3.mp4"), find(t, "segments", "hevc-eac3.mkv"), find(t, "segments", "hevc-eac3-fragments.mp4"),
	}
	for _, m := range files {
		keys, _ := keyFrames(t, m, mediabox.Native, nil)
		lists = append(lists, keys)
	}
	for range 30 {
		lists = append(lists, strangeKeys(random, files[0].size))
	}
	for i, m := range files {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			for j, keys := range lists {
				if i == j {
					continue
				}
				from := len(keys.Frames) / 2
				start := time.Now()
				_, report, err := engine(t, mediabox.Native).WriteSegment(t.Context(), m.open(t), io.Discard,
					mediabox.SegmentOptions{Tracks: everySound, Keys: keys, From: from, To: from + 1})
				if !acceptable(report.Reason) || exceeded(report, time.Since(start)) {
					t.Errorf("list %d: %v, %+v", j, err, report)
				}
			}
		})
	}
}

// strangeKeys returns a list with numbers that no file has, or that one of this size could
// have.
func strangeKeys(random *rand.Rand, size int64) *mediabox.KeyFrames {
	number := func() int64 {
		switch random.IntN(5) {
		case 0:
			return random.Int64()
		case 1:
			return -random.Int64()
		case 2:
			return -1
		default:
			return random.Int64N(size + 10)
		}
	}
	keys := &mediabox.KeyFrames{}
	for range 5 {
		keys.Frames = append(keys.Frames, mediabox.KeyFrame{
			Time: number(), Start: time.Duration(number()), Position: number(), Fragment: number(),
		})
	}
	return keys
}

// someSegment returns options for a segment of a file that may be damaged: mostly with its
// own list, and else with a strange one.
func someSegment(t testing.TB, e *mediabox.Engine, random *rand.Rand, source mediabox.Source, limits mediabox.Limits) mediabox.SegmentOptions {
	keys, _, err := e.KeyFrames(t.Context(), source, mediabox.KeyFrameOptions{Limits: limits})
	if err != nil || len(keys.Frames) == 0 || random.IntN(4) == 0 {
		keys = strangeKeys(random, source.Size)
	}
	from := random.IntN(len(keys.Frames))
	return mediabox.SegmentOptions{
		Limits: limits, Tracks: everySound, Keys: keys, From: from, To: from + 1 + random.IntN(len(keys.Frames)-from),
	}
}

// The header and a segment of hostile files.
func TestHostileFilesSegments(t *testing.T) {
	for _, m := range media(t, "hostile") {
		for _, backend := range backends {
			t.Run(strings.TrimSuffix(m.name, filepath.Ext(m.name))+"/"+backend.String(), func(t *testing.T) {
				t.Parallel()
				limits := mediabox.Limits{Work: 10 * time.Second}
				e := engine(t, backend)
				options := someSegment(t, e, rand.New(rand.NewPCG(1, 2)), m.open(t), limits)
				for job, run := range map[string]func() (*mediabox.Part, mediabox.Report, error){
					"header": func() (*mediabox.Part, mediabox.Report, error) {
						return e.WriteHeader(t.Context(), m.open(t), io.Discard, mediabox.HeaderOptions{Limits: limits, Tracks: everySound})
					},
					"segment": func() (*mediabox.Part, mediabox.Report, error) {
						return e.WriteSegment(t.Context(), m.open(t), io.Discard, options)
					},
				} {
					start := time.Now()
					_, report, err := run()
					took := time.Since(start)
					t.Logf("%s: %q after %v, %v work, %d MiB of memory, %d MiB in %d requests, %d MiB written", job, report.Reason,
						took.Round(time.Millisecond), report.Work.Round(time.Millisecond), report.PeakMemory>>20,
						report.ReadBytes>>20, report.Requests, report.WrittenBytes>>20)
					if !acceptable(report.Reason) {
						t.Errorf("the %s ended with %v", job, err)
					}
					if exceeded(report, took) {
						t.Errorf("a limit was exceeded: it took %v, %+v", took, report)
					}
				}
			})
		}
	}
}
