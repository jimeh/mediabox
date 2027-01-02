package testmedia

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// made is what one header or segment was, and how it was made.
type made struct {
	data   []byte
	part   *mediabox.Part
	report mediabox.Report
}

// makeWith makes the header, and the segments between the cuts in random order.
func makeWith(t *testing.T, m medium, tracks mediabox.Tracks, keys *mediabox.KeyFrames, cuts []int) (made, []made) {
	t.Helper()
	var header made
	header.data, header.part, header.report, _ = writeHeader(t, m, mediabox.Native, tracks)
	if header.part == nil || len(cuts) == 0 {
		return header, nil
	}
	segments := make([]made, len(cuts)-1)
	for _, i := range rand.Perm(len(segments)) {
		s := &segments[i]
		s.data, s.part, s.report, _ = writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{
			Tracks: header.part.Tracks, Keys: keys, From: cuts[i], To: cuts[i+1],
		})
	}
	return header, segments
}

// samplesOf returns the samples of a track in all segments, and when its edit list starts.
func samplesOf(t *testing.T, header made, segments []made, stream int) ([]sample, int64) {
	t.Helper()
	all := readHeader(t, header.data)
	for i, s := range segments {
		all.add(i, s.data)
	}
	tr := all.tracks[uint32(stream+1)]
	return tr.samples, tr.hidden
}

// trackBox returns the trak of a stream.
func trackBox(t *testing.T, header []byte, stream int) []byte {
	t.Helper()
	var found []byte
	j := &joined{t: t}
	j.inside(header, func(kind string, body []byte) {
		if kind != "moov" {
			return
		}
		j.inside(body, func(kind string, body []byte) {
			if kind == "trak" && binary.BigEndian.Uint32(body[20:]) == uint32(stream+1) {
				found = body
			}
		})
	})
	if found == nil {
		t.Fatalf("the header has no track for stream %d", stream)
	}
	return found
}

// wantSameRun compares a header or a segment of a sound with that of the same sound and the film.
func wantSameRun(t *testing.T, what string, with, alone made) {
	t.Helper()
	if with.report.Reason != alone.report.Reason {
		t.Errorf("%s: it ends with %q, and without the film with %q", what, with.report.Reason, alone.report.Reason)
		return
	}
	if alone.report.Requests > with.report.Requests || alone.report.ReadBytes > with.report.ReadBytes {
		t.Errorf("%s: %d bytes in %d requests, and without the film %d in %d", what,
			with.report.ReadBytes, with.report.Requests, alone.report.ReadBytes, alone.report.Requests)
	}
	if with.part == nil {
		return
	}
	want := with.part.Tracks
	want.NoFilm = true
	if !reflect.DeepEqual(alone.part.Tracks, want) {
		t.Errorf("%s: the tracks are %+v, want %+v", what, alone.part.Tracks, want)
	}
	if a, b := with.part, alone.part; a.Start != b.Start || a.Cut != b.Cut || b.Refused > a.Refused {
		t.Errorf("%s: the part is %+v, and without the film %+v", what, a, b)
	}
}

// A sound without the film is the same as with it, in segments that were made in any order: its
// description, packets, times, lengths and edit list. It is not read in another way, and ends with
// the same reason.
func TestSoundWithoutFilm(t *testing.T) {
	each(t, media(t, "small", "files", "long", "keys", "segments", "public"), func(t *testing.T, m medium) {
		probed, _ := probe(t, m, mediabox.Native)
		facts := &probed.Facts
		asked := sounds(facts)
		if len(films(facts)) == 0 || len(asked) == 0 {
			t.Skip("it has no film or no sound")
		}
		keys, _ := keyFrames(t, m, mediabox.Native, nil)
		var cuts []int
		if len(keys.Frames) > 0 {
			cuts = cutsOf(m, keys, facts)
		}
		if m.group != "segments" && len(cuts) > 12 {
			// Fewer and longer segments are enough there, because each one is made up to three times.
			end := cuts[len(cuts)-1]
			cuts = append(everyFourth(cuts[:len(cuts)-1]), end)
		}
		var every made
		var everySegment []made
		if len(asked) > 1 {
			every, everySegment = makeWith(t, m, mediabox.Tracks{Sound: asked}, keys, cuts)
		}
		if len(asked) > 3 {
			asked = []int{asked[0], asked[len(asked)/2], asked[len(asked)-1]}
		}
		empty := 0
		for _, stream := range asked {
			only := mediabox.Tracks{Sound: []int{stream}}
			with, withSegments := makeWith(t, m, only, keys, cuts)
			only.NoFilm = true
			alone, aloneSegments := makeWith(t, m, only, keys, cuts)
			if with.part == nil {
				// Without the film, it does not matter that MP4 cannot store it, see the test of that below.
				t.Logf("sound %d has no header with the film, and without it %q", stream, alone.report.Reason)
				continue
			}
			if len(with.part.Tracks.Sound) == 0 {
				if alone.part != nil || alone.report.Reason != mediabox.ReasonUnsupported {
					t.Errorf("sound %d cannot be in a header, but without the film it ends with %q", stream, alone.report.Reason)
				}
				continue
			}
			wantSameRun(t, fmt.Sprintf("header of %d", stream), with, alone)
			if t.Failed() {
				return
			}
			if !reflect.DeepEqual(alone.part.Codecs, with.part.Codecs[1:]) {
				t.Errorf("sound %d: the codec is %+v, want %+v", stream, alone.part.Codecs, with.part.Codecs[1:])
			}
			if !bytes.Equal(trackBox(t, with.data, stream), trackBox(t, alone.data, stream)) {
				t.Errorf("sound %d has another description without the film", stream)
			}
			for i := range withSegments {
				wantSameRun(t, fmt.Sprintf("segment %d of %d", i, stream), withSegments[i], aloneSegments[i])
				if part := aloneSegments[i].part; part != nil {
					if part.Empty != (len(aloneSegments[i].data) == 0) {
						t.Errorf("segment %d of %d: Empty is %v, and it has %d bytes", i, stream, part.Empty, len(aloneSegments[i].data))
					}
					if part.Empty {
						empty++
					}
				}
			}
			if t.Failed() {
				return
			}
			samples, hidden := samplesOf(t, with, withSegments, stream)
			got, gotHidden := samplesOf(t, alone, aloneSegments, stream)
			wantSameSamples(t, fmt.Sprintf("sound %d without the film", stream), samples, got)
			if hidden != gotHidden {
				t.Errorf("sound %d: the edit list starts at %d, and with the film at %d", stream, gotHidden, hidden)
			}
			if every.part == nil {
				continue
			}
			// With other sounds, a fragment can end elsewhere, and then the length in front of a gap differs.
			others, otherHidden := samplesOf(t, every, everySegment, stream)
			for _, list := range [][]sample{others, got} {
				for i := range list {
					list[i].duration = 0
				}
			}
			wantSameSamples(t, fmt.Sprintf("sound %d without the others", stream), others, got)
			if otherHidden != gotHidden {
				t.Errorf("sound %d: the edit list starts at %d, and with all sounds at %d", stream, gotHidden, otherHidden)
			}
		}
		t.Logf("%d segments of each of %d sounds, %d of them empty", max(len(cuts)-1, 0), len(asked), empty)
	})
}

func everyFourth(cuts []int) []int {
	var some []int
	for i := 0; i < len(cuts); i += 4 {
		some = append(some, cuts[i])
	}
	return some
}

func wantSameSamples(t *testing.T, what string, want, got []sample) {
	t.Helper()
	if len(want) != len(got) {
		t.Errorf("%s has %d packets, want %d", what, len(got), len(want))
		return
	}
	for i := range want {
		if want[i] != got[i] {
			t.Errorf("%s: packet %d of %d is %+v, want %+v", what, i, len(want), got[i], want[i])
			return
		}
	}
}

// A segment has nothing where its sound has not begun, has a gap or has ended, and says so. That is no
// damage.
func TestEmptySegments(t *testing.T) {
	for _, c := range []struct {
		name     string
		sound    int
		from, to time.Duration
		empty    bool
	}{
		{"sound-only-in-the-middle.mkv", 2, 4 * time.Second, 9 * time.Second, true},
		{"sound-only-in-the-middle.mkv", 2, 12 * time.Second, 16 * time.Second, false},
		{"sound-stored-very-late-with-a-gap.mkv", 1, 34 * time.Second, 40 * time.Second, true},
		{"sound-stored-very-late-with-a-gap.mkv", 1, 50 * time.Second, 55 * time.Second, false},
		{"sound-stored-very-late-and-ends.mkv", 2, 30 * time.Second, 40 * time.Second, true},
		{"sound-stored-very-late-and-ends.mkv", 1, 30 * time.Second, 40 * time.Second, false},
	} {
		t.Run(fmt.Sprintf("%s/%d from %v", c.name, c.sound, c.from), func(t *testing.T) {
			t.Parallel()
			m := find(t, "segments", c.name)
			keys, _ := keyFrames(t, m, mediabox.Native, nil)
			at := func(start time.Duration) int {
				return slices.IndexFunc(keys.Frames, func(k mediabox.KeyFrame) bool { return k.Start >= start })
			}
			from, to := at(c.from), at(c.to)
			if from < 0 || to <= from {
				t.Fatalf("the film has no key frames there")
			}
			for _, noFilm := range []bool{true, false} {
				data, part, report, err := writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{
					Tracks: mediabox.Tracks{NoFilm: noFilm, Sound: []int{c.sound}}, Keys: keys, From: from, To: to,
				})
				if err != nil {
					t.Fatalf("%v, %+v", err, report)
				}
				if want := noFilm && c.empty; part.Empty != want || (len(data) == 0) != want || part.Cut {
					t.Errorf("without the film %v: got %+v and %d bytes", noFilm, part, len(data))
				}
			}
		})
	}
}

// The film is in a codec that MP4 cannot store, so there is no header or segment with it. Without the
// film, its sound has both.
func TestSoundOfFilmThatCannotBeStored(t *testing.T) {
	m := find(t, "segments", "film-not-for-mp4.mkv")
	keys, _ := keyFrames(t, m, mediabox.Native, nil)
	if len(keys.Frames) < 2 {
		t.Fatalf("the film has %d key frames", len(keys.Frames))
	}
	for _, noFilm := range []bool{false, true} {
		tracks := mediabox.Tracks{NoFilm: noFilm, Sound: []int{1}}
		header, part, headerReport, _ := writeHeader(t, m, mediabox.Native, tracks)
		segment, _, segmentReport, _ := writeSegment(t, m, mediabox.Native, mediabox.SegmentOptions{Tracks: tracks, Keys: keys, To: 1})
		want := mediabox.ReasonUnsupported
		if noFilm {
			want = ""
		}
		if headerReport.Reason != want || segmentReport.Reason != want {
			t.Errorf("without the film %v: the header ends with %q and the segment with %q, want %q",
				noFilm, headerReport.Reason, segmentReport.Reason, want)
		}
		if (len(header) > 0) != noFilm || (len(segment) > 0) != noFilm {
			t.Errorf("without the film %v: the header has %d bytes and the segment %d", noFilm, len(header), len(segment))
		}
		if noFilm && (part == nil || !slices.Equal(part.Codecs, []mediabox.TrackCodec{{Stream: 1, Codec: "mp4a.40.2"}})) {
			t.Errorf("the part is %+v", part)
		}
	}
}

// --- the names of codecs ---

// Names that were made by hand from what ffprobe says about the file, and from the bytes of its
// codec headers.
var codecNames = map[string][]string{
	"h264-444-old-x264.mkv":                {"avc1.f4001e", "mp4a.40.2"},
	"h264-mp3.mkv":                         {"avc1.64001e", "mp4a.6B"},
	"hevc-eac3.mp4":                        {"hvc1.2.4.L63.90", "ec-3"},
	"vp9-vorbis.webm":                      {"vp09.00.11.08", ""},
	"av1-opus.mp4":                         {"av01.0.00M.08", "Opus"},
	"ts_sample_h265.ts":                    {"hvc1.1.6.L90.90"},
	"ts-two-programmes.ts":                 {"avc1.640015", "mp4a.6B", "mp4a.6B"}, // the sound is MP2
	"sound-ends-early.mkv":                 {"avc1.42c029", "fLaC", "ac-3", "ec-3", "mp4a.40.2"},
	"mp4_hlg10-color-test.mp4":             {"hvc1.2.4.L153", "mp4a.40.2"},
	"mp4_hdr10-av1.mp4":                    {"av01.0.31M.10.0.110.09.16.09.0", "mp4a.40.2"},
	"mkv_sample_av1.mkv":                   {"av01.0.05M.10.0.110.09.18.09.0"},
	"Test-Jellyfin-1080p-AV1-HDR10-3M.mp4": {"av01.0.09M.10.0.111.09.16.09.0"},
	"Test-Jellyfin-1080p-DV-P5.mp4":        {"dvh1.05.05"},
	"Test-Jellyfin-1080p-DV-P8.1.mp4":      {"hvc1.2.4.L123.B0 dvh1.08.05/db1p"},
	"Test-Jellyfin-1080p-DV-P8.4.mp4":      {"hvc1.2.4.L123.B0 dvh1.08.05/db4h"},
}

// The profiles of FFmpeg, as the numbers that the standards give them.
var profileNumbers = map[string]map[string]string{
	"h264": {
		"Constrained Baseline": "42", "Baseline": "42", "Main": "4d", "Extended": "58", "High": "64",
		"High 10": "6e", "High 4:2:2": "7a", "High 4:4:4 Predictive": "f4",
	},
	"hevc": {"Main": "1", "Main 10": "2", "Main Still Picture": "3", "Rext": "4"},
	"av1":  {"Main": "0", "High": "1", "Professional": "2"},
	"vp9":  {"Profile 0": "00", "Profile 1": "01", "Profile 2": "02", "Profile 3": "03"},
	// A file may only say LC, and that there is more is then first seen in the packets.
	"aac": {"Main": "1", "LC": "2", "SSR": "3", "LTP": "4", "HE-AAC": "(2|5)", "HE-AACv2": "(2|5|29)", "xHE-AAC": "42"},
}

// nameFrom returns an expression for the names that fit to what ffprobe says about a stream. What it
// does not know, such as when the sound is stored late, can be anything.
func nameFrom(s probedStream) (codec, supplemental string) {
	profile, known := profileNumbers[s.Codec][s.Profile]
	if !known {
		profile = "[0-9a-f]+"
	}
	level, depth := "[0-9a-f]+", "08"
	if s.Level != nil && *s.Level > 0 {
		level = fmt.Sprintf("%02d", *s.Level)
		if s.Codec == "h264" {
			level = fmt.Sprintf("%02x", *s.Level)
		}
	}
	if digits := regexp.MustCompile(`p(10|12)le$`).FindStringSubmatch(s.PixelFormat); digits != nil {
		depth = digits[1]
	}
	for _, side := range s.Side {
		if side.Type != "DOVI configuration record" {
			continue
		}
		brand := map[int]string{1: "db1p", 2: "db2g", 4: "db4h"}[side.Compatibility]
		switch {
		case s.Codec == "hevc" && side.Profile == 5:
			return fmt.Sprintf(`dvh1\.05\.%02d`, side.Level), ""
		case s.Codec == "hevc" && side.Profile == 8 && brand != "":
			supplemental = fmt.Sprintf(`dvh1\.08\.%02d/%s`, side.Level, brand)
		case s.Codec == "av1" && side.Profile == 10 && brand != "":
			supplemental = fmt.Sprintf(`dav1\.10\.%02d/%s`, side.Level, brand)
		}
	}
	switch s.Codec {
	case "h264":
		codec = fmt.Sprintf(`avc1\.%s[0-9a-f]{2}%s`, profile, level)
	case "hevc":
		codec = fmt.Sprintf(`hvc1\.%s\.[0-9A-F]+\.[LH]%s(\.[0-9A-F]+)*`, profile, level)
	case "av1":
		codec = fmt.Sprintf(`av01\.%s\.%s[MH]\.%s(\.[01]\.[01]{2}[0-3](\.[0-9]{2}){3}\.[01])?`, profile, level, depth)
	case "vp9": // ffprobe does not know its level
		codec = fmt.Sprintf(`vp09\.%s\.[1-6][0-2]\.%s(\.[0-9]{2}){0,5}`, profile, depth)
	case "aac":
		codec = `mp4a\.40\.` + profile
	case "mp2", "mp3":
		codec = `mp4a\.69`
		if number(s.SampleRate) > 24000 {
			codec = `mp4a\.6B`
		}
	case "ac3":
		codec = "ac-3"
	case "eac3":
		codec = "ec-3"
	case "opus":
		codec = "Opus"
	case "flac":
		codec = "fLaC"
	}
	return codec, supplemental
}

// The names of the codecs have the numbers that ffprobe finds in the file, which reads it on its own.
func TestCodecNames(t *testing.T) {
	_, err := os.Stat(ffprobe)
	canAsk := err == nil
	// Native FFmpeg cannot open these, see TestSegments.
	closed := []string{"fragments-cut-off-in-a-head.mp4", "fragments-damaged-head-hidden.mp4"}
	each(t, media(t, "small", "files", "long", "keys", "segments", "public"), func(t *testing.T, m medium) {
		_, part, report, err := writeHeader(t, m, mediabox.Native, everySound)
		if err != nil {
			if report.Reason == mediabox.ReasonProtocol {
				t.Fatalf("%v, %+v", err, report)
			}
			t.Skipf("it has no header: %v", report.Reason)
		}
		var names []string
		for _, c := range part.Codecs {
			names = append(names, strings.TrimSpace(c.Codec+" "+c.Supplemental))
		}
		t.Logf("%q", names)
		if want, ok := codecNames[m.name]; ok && !slices.Equal(names, want) {
			t.Errorf("the names are %q, want %q", names, want)
		}
		if !canAsk || slices.Contains(closed, m.name) {
			return
		}
		streams := ask(t, m, "-show_streams").Streams
		for i, stream := range append([]int{*part.Tracks.Film}, part.Tracks.Sound...) {
			got := part.Codecs[i]
			codec, supplemental := nameFrom(streams[stream])
			if got.Stream != stream || !regexp.MustCompile("^"+codec+"$").MatchString(got.Codec) ||
				!regexp.MustCompile("^"+supplemental+"$").MatchString(got.Supplemental) {
				t.Errorf("the names of stream %d are %+v, and ffprobe says %s, %s", stream, got, codec, supplemental)
			}
		}
	})
}
