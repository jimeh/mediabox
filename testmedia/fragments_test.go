package testmedia

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/jimeh/mediabox"
)

// box is one box of an MP4 file that is not in another one.
type box struct {
	kind       string
	start, end int
}

func boxes(t *testing.T, data []byte) []box {
	t.Helper()
	var found []box
	for at := 0; at < len(data); {
		size := int(binary.BigEndian.Uint32(data[at:]))
		if size < 8 || size > len(data)-at {
			t.Fatalf("the box at %d has %d bytes", at, size)
		}
		found = append(found, box{string(data[at+4 : at+8]), at, at + size})
		at += size
	}
	return found
}

func only(all []box, kind string) []box {
	return slices.DeleteFunc(slices.Clone(all), func(b box) bool { return b.kind != kind })
}

// factsOf returns the facts of a changed MP4 file, without the bit rates, which
// depend on its size.
func factsOf(t *testing.T, data []byte) (mediabox.Facts, mediabox.Report) {
	t.Helper()
	source := mediabox.FromReaderAt(bytes.NewReader(data), int64(len(data)))
	source.Extension = ".mp4"
	found, report, err := engine(t, mediabox.Native).Probe(t.Context(), source, mediabox.ProbeOptions{})
	if err != nil {
		t.Fatalf("%v, %+v", err, report)
	}
	found.Facts.BitRate = 0
	return found.Facts, report
}

// withoutEnds returns the facts of a file whose end is not known.
func withoutEnds(facts mediabox.Facts) mediabox.Facts {
	facts.Duration, facts.DurationFrom = nil, ""
	facts.Streams = slices.Clone(facts.Streams)
	for i := range facts.Streams {
		facts.Streams[i].End, facts.Streams[i].Duration = nil, nil
	}
	return facts
}

// Fragments that do not say their time follow the ones before. If nothing says
// the time, the end is not known.
func TestFragmentsWithoutTime(t *testing.T) {
	for _, name := range []string{
		"fragments-sound-goes-on.mp4", "fragments-start-late.mp4", "fragments-index-stops-early.mp4",
		"fragments-one-track-ends-early.mp4",
	} {
		original := []byte(read(t, find(t, "long", name).path))
		fragments := only(boxes(t, original), "moof")
		last := len(fragments) - 1
		want, _ := factsOf(t, original)
		for part, hidden := range map[string]func(int) bool{
			"last":              func(i int) bool { return i == last },
			"last ones":         func(i int) bool { return i > last-7 },
			"every second one":  func(i int) bool { return i%2 == 1 },
			"all but the first": func(i int) bool { return i > 0 },
			"one in between":    func(i int) bool { return i == last-1 },
			"all":               func(int) bool { return true },
		} {
			t.Run(name+"/"+part, func(t *testing.T) {
				data := bytes.Clone(original)
				for i, b := range fragments {
					if hidden(i) {
						copy(data[b.start:], bytes.ReplaceAll(data[b.start:b.end], []byte("tfdt"), []byte("free")))
					}
				}
				got, _ := factsOf(t, data)
				want := want
				if part == "all" {
					want = withoutEnds(want)
				}
				if a, b := record(t, want), record(t, got); a != b {
					t.Errorf("the facts are different:\n%s", difference(a, b))
				}
			})
		}
	}
}

// With something at the end of the file that is no box, no fragment leads to its
// end. Then the end is not known, and the search does not go through all of the
// fragments again from each of them.
func TestFragmentsBeforeGarbage(t *testing.T) {
	original := []byte(read(t, find(t, "long", "fragments-one-track-ends-early.mp4").path))
	want, _ := factsOf(t, original)
	got, report := factsOf(t, append(original, make([]byte, 100)...))
	if a, b := record(t, withoutEnds(want)), record(t, got); a != b {
		t.Errorf("the facts are different:\n%s", difference(a, b))
	}
	if requests, _ := needs("fragments-one-track-ends-early.mp4"); report.Requests > requests {
		t.Errorf("there were %d requests", report.Requests)
	}
}

// The header of an MP4 file can be behind many large boxes. If it takes too many
// requests to find, FFmpeg does not go through all fragments either.
func TestHeaderFarAway(t *testing.T) {
	far := func(t *testing.T, data []byte, before string, count int) []byte {
		t.Helper()
		at := only(boxes(t, data), before)[0].start
		const size = 100 << 10
		empty := append(binary.BigEndian.AppendUint32(nil, size), "free"...)
		empty = append(empty, make([]byte, size-len(empty))...)
		return slices.Concat(data[:at], bytes.Repeat(empty, count), data[at:])
	}
	t.Run("fragments", func(t *testing.T) {
		original := []byte(read(t, find(t, "long", "fragments-one-track-ends-early.mp4").path))
		want, _ := factsOf(t, original)
		near, _ := factsOf(t, far(t, original, "moov", 50))
		if a, b := record(t, want), record(t, near); a != b {
			t.Errorf("the facts are different:\n%s", difference(a, b))
		}
		got, report := factsOf(t, far(t, original, "moov", 100))
		want = withoutEnds(want)
		if a, b := record(t, want), record(t, got); a != b {
			t.Errorf("the facts are different:\n%s", difference(a, b))
		}
		// 64 to look for the header, and 100 of FFmpeg.
		if report.Requests > 180 {
			t.Errorf("there were %d requests", report.Requests)
		}
	})
	// A box with a long size has a header of 16 bytes, of which the last request can
	// have given only half.
	t.Run("long sizes", func(t *testing.T) {
		original := []byte(read(t, find(t, "long", "fragments-one-track-ends-early.mp4").path))
		at := only(boxes(t, original), "moov")[0].start
		const size, count = 64<<10 - 8, 300
		empty := append([]byte("\x00\x00\x00\x01free"), binary.BigEndian.AppendUint64(nil, size)...)
		empty = append(empty, make([]byte, size-len(empty))...)
		_, report := factsOf(t, slices.Concat(original[:at], bytes.Repeat(empty, count), original[at:]))
		if report.Requests > 64+count {
			t.Errorf("there were %d requests", report.Requests)
		}
	})
	t.Run("many boxes in the header", func(t *testing.T) {
		original := []byte(read(t, find(t, "long", "fragments.mp4").path))
		header := only(boxes(t, original), "moov")[0]
		at := bytes.Index(original[header.start:header.end], []byte("mvex")) - 4 + header.start
		empty := bytes.Repeat([]byte("\x00\x00\x00\x08free"), 600)
		changed := slices.Concat(original[:at], empty, original[at:])
		binary.BigEndian.PutUint32(changed[header.start:], uint32(header.end-header.start+len(empty)))
		want, _ := factsOf(t, original)
		got, report := factsOf(t, changed)
		if a, b := record(t, withoutEnds(want)), record(t, got); a != b {
			t.Errorf("the facts are different:\n%s", difference(a, b))
		}
		if report.Requests > 20 {
			t.Errorf("there were %d requests", report.Requests)
		}
	})
	t.Run("no fragments", func(t *testing.T) {
		original := []byte(read(t, find(t, "files", "mp4-sound-stored-far-away.mp4").path))
		changed := far(t, original, "moov", 100)
		want, _ := factsOf(t, original)
		got, _ := factsOf(t, changed)
		if a, b := record(t, want), record(t, got); a != b {
			t.Errorf("the facts are different:\n%s", difference(a, b))
		}
		list := func(data []byte) *mediabox.Packets {
			t.Helper()
			source := mediabox.FromReaderAt(bytes.NewReader(data), int64(len(data)))
			found, report, err := engine(t, mediabox.Native).Packets(t.Context(), source,
				mediabox.PacketOptions{Limits: whole(medium{size: source.Size})})
			if err != nil {
				t.Fatalf("%v, %+v", err, report)
			}
			return found
		}
		if a, b := list(original), list(changed); !slices.Equal(a.Packets, b.Packets) {
			t.Errorf("there are %d packets, and %d without the boxes, or they differ", len(b.Packets), len(a.Packets))
		}
	})
}
