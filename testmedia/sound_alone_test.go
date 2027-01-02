package testmedia

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"reflect"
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
				// Without the film, it does not matter that MP4 cannot describe the film.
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

// --- the names of codecs ---

// entryOf returns the name of the sample entry of a track, and the boxes in it.
func entryOf(t *testing.T, header []byte, stream int) (string, map[string][]byte) {
	t.Helper()
	j := &joined{t: t}
	var name string
	found := map[string][]byte{}
	var visit func(kind string, body []byte)
	visit = func(kind string, body []byte) {
		switch kind {
		case "mdia", "minf", "stbl":
			j.inside(body, visit)
		case "stsd":
			j.inside(body[8:], func(kind string, body []byte) {
				name = kind
				fixed := 28 // of a sound, and of a picture
				if slices.Contains([]string{"avc1", "hvc1", "hev1", "dvh1", "av01", "vp09", "mp4v", "vvc1"}, kind) {
					fixed = 78
				}
				if !slices.Contains([]string{"avc1", "hvc1", "dvh1", "av01", "vp09", "mp4a"}, kind) {
					return // nothing in the others is looked at
				}
				j.inside(body[fixed:], func(kind string, body []byte) { found[kind] = body })
			})
		}
	}
	j.inside(trackBox(t, header, stream), visit)
	return name, found
}

// nameOf makes the names of a codec from the boxes that the muxer wrote, as RFC 6381 and the standard
// of each codec say. A box that lacks something gives none.
func nameOf(entry string, in map[string][]byte) (codec, supplemental string) {
	dolby := func(name string, profile int) string {
		for _, kind := range []string{"dvcC", "dvvC"} {
			b := in[kind]
			if len(b) < 5 || int(b[2]>>1) != profile {
				continue
			}
			level, compatible := int(b[2]&1)<<5|int(b[3]>>3), b[4]>>4
			if brand := map[byte]string{1: "/db1p", 2: "/db2g", 4: "/db4h"}[compatible]; brand != "" || profile == 5 {
				return fmt.Sprintf("%s.%02d.%02d%s", name, profile, level, brand)
			}
		}
		return ""
	}
	switch entry {
	case "avc1":
		if b := in["avcC"]; len(b) > 3 {
			codec = fmt.Sprintf("avc1.%02x%02x%02x", b[1], b[2], b[3])
		}
	case "dvh1":
		codec = dolby("dvh1", 5)
	case "hvc1":
		b := in["hvcC"]
		if len(b) < 23 {
			return "", ""
		}
		flags, tier := uint32(0), 'L'
		for i := range 32 {
			flags |= uint32(b[2+i/8]>>(7-i%8)&1) << i
		}
		if b[1]&0x20 != 0 {
			tier = 'H'
		}
		codec = fmt.Sprintf("hvc1.%s%d.%X.%c%d", []string{"", "A", "B", "C"}[b[1]>>6], b[1]&31, flags, tier, b[12])
		for _, limit := range bytes.TrimRight(b[6:12], "\x00") {
			codec += fmt.Sprintf(".%X", limit)
		}
		supplemental = dolby("dvh1", 8)
	case "av01":
		if b := in["av1C"]; len(b) >= 4 {
			tier, depth := 'M', 8+int(b[2]>>6&1)*2+int(b[2]>>5&1)*2
			if b[2]>>7 != 0 {
				tier = 'H'
			}
			codec = fmt.Sprintf("av01.%d.%02d%c.%02d", b[1]>>5, b[1]&31, tier, depth)
		}
		supplemental = dolby("dav1", 10)
	case "vp09":
		if b := in["vpcC"]; len(b) >= 7 {
			codec = fmt.Sprintf("vp09.%02d.%02d.%02d", b[4], b[5], b[6]>>4)
		}
	case "mp4a":
		object, description := objectOf(in["esds"])
		switch {
		case object == 0x40 && len(description) >= 2:
			kind := int(description[0] >> 3)
			if kind == 31 {
				kind = 32 + int(binary.BigEndian.Uint16(description)>>5&63)
			}
			codec = fmt.Sprintf("mp4a.40.%d", kind)
		case object == 0x6B || object == 0x69:
			codec = fmt.Sprintf("mp4a.%X", object)
		}
	case "ac-3", "ec-3", "Opus", "fLaC":
		codec = entry
	}
	return codec, supplemental
}

// objectOf returns the type of object in an esds, and the description of the decoder.
func objectOf(esds []byte) (object byte, description []byte) {
	skip := func(b []byte, tag byte, head int) []byte {
		if len(b) == 0 || b[0] != tag {
			return nil
		}
		at := 1
		for at < len(b) && b[at]&0x80 != 0 {
			at++
		}
		return b[min(at+1+head, len(b)):]
	}
	if len(esds) < 4 {
		return 0, nil
	}
	decoder := skip(skip(esds[4:], 3, 3), 4, 0)
	if len(decoder) < 13 {
		return 0, nil
	}
	return decoder[0], skip(decoder[13:], 5, 0)
}

// Names that were compared by hand with what ffprobe says about the file.
var codecNames = map[string][]string{
	"h264-444-old-x264.mkv":                {"avc1.f4001e", "mp4a.40.2"},
	"h264-mp3.mkv":                         {"avc1.64001e", "mp4a.6B"},
	"hevc-eac3.mp4":                        {"hvc1.2.4.L63.90", "ec-3"},
	"vp9-vorbis.webm":                      {"vp09.00.11.08", ""},
	"av1-opus.mp4":                         {"av01.0.00M.08", "Opus"},
	"ts_sample_h265.ts":                    {"hvc1.1.6.L90.90"},
	"Test-Jellyfin-1080p-AV1-HDR10-3M.mp4": {"av01.0.09M.10.0.111.09.16.09.0"},
	"Test-Jellyfin-1080p-DV-P5.mp4":        {"dvh1.05.05"},
	"Test-Jellyfin-1080p-DV-P8.1.mp4":      {"hvc1.2.4.L123.B0 dvh1.08.05/db1p"},
	"Test-Jellyfin-1080p-DV-P8.4.mp4":      {"hvc1.2.4.L123.B0 dvh1.08.05/db4h"},
}

// The names of the codecs are those that the muxer's own boxes say.
func TestCodecNames(t *testing.T) {
	each(t, media(t, "small", "files", "long", "keys", "segments", "public"), func(t *testing.T, m medium) {
		probed, _ := probe(t, m, mediabox.Native)
		header, part, report, err := writeHeader(t, m, mediabox.Native, everySound)
		if err != nil {
			if report.Reason == mediabox.ReasonProtocol {
				t.Fatalf("%v, %+v", err, report)
			}
			t.Skipf("it has no header: %v", report.Reason)
		}
		var names []string
		for i, stream := range append([]int{*part.Tracks.Film}, part.Tracks.Sound...) {
			got := part.Codecs[i]
			entry, in := entryOf(t, header, stream)
			want := mediabox.TrackCodec{Stream: stream}
			want.Codec, want.Supplemental = nameOf(entry, in)
			if probed.Facts.Streams[stream].Codec == "mp2" {
				want.Codec = "" // the muxer writes the type of MP3, which browsers would believe
			}
			// The name of AV1 can go on with its colours, which are not in the fixed part of its box.
			if entry == "av01" && strings.HasPrefix(got.Codec, want.Codec+".") {
				want.Codec = got.Codec
			}
			if got != want {
				t.Errorf("the codec of %s is %+v, and the header says %+v", entry, got, want)
			}
			names = append(names, strings.TrimSpace(got.Codec+" "+got.Supplemental))
		}
		if want, ok := codecNames[m.name]; ok && !slices.Equal(names, want) {
			t.Errorf("the names are %q, want %q", names, want)
		}
		t.Logf("%q", names)
	})
}
