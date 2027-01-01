package testmedia

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/big"
	"math/bits"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// damaged has the files with a fragment whose head cannot be read. Packets and KeyFrames
// both give what is in front of it, and end with this reason.
var damaged = map[string]mediabox.Reason{
	"fragments-cut-off-in-a-head.mp4": mediabox.ReasonInvalid,
	"fragments-too-many-samples.mp4":  mediabox.ReasonMemory,
}

// cutOff has the files whose sample table has pictures that are missing, so KeyFrames
// gives an error too. FFmpeg gives their packets up to the end without an error, and the
// last one is only a part.
var cutOff = []string{
	"mp4-cut-off.mp4", "mp4-cut-off-behind-the-keys.mp4", "mp4-keys-not-listed-cut-off.mp4", "mp4-only-key-frames-cut-off.mp4",
}

// notMarked has the key frame of a Matroska file that only the picture itself shows to
// be one, counted from 0. FFmpeg does not say in which cluster it is.
var notMarked = map[string]int{"cues-key-frame-not-marked.mkv": 14}

// keyFrames returns the list of a healthy file with the default limits, or what there
// is of damaged and cutOff.
func keyFrames(t testing.TB, m medium, backend mediabox.Backend, stream *int) (*mediabox.KeyFrames, mediabox.Report) {
	t.Helper()
	list, report, err := engine(t, backend).KeyFrames(t.Context(), m.open(t), mediabox.KeyFrameOptions{Stream: stream})
	want := damaged[m.name]
	if slices.Contains(cutOff, m.name) {
		want = mediabox.ReasonInvalid
	}
	if report.Reason != want || list == nil {
		t.Fatalf("%v: %v, %+v", backend, err, report)
	}
	return list, report
}

// films returns the numbers of the streams that are neither sound nor a cover.
func films(facts *mediabox.Facts) []int {
	var found []int
	for _, s := range facts.Streams {
		if s.Kind == mediabox.KindVideo &&
			!slices.Contains(s.Dispositions, "attached_pic") && !slices.Contains(s.Dispositions, "timed_thumbnails") {
			found = append(found, s.Index)
		}
	}
	return found
}

// Both runners list the key frames that Packets has, for each film of every file, and
// the default limits are enough.
func TestKeyFrames(t *testing.T) {
	each(t, media(t, "small", "files", "long", "keys", "public"), func(t *testing.T, m medium) {
		facts, _ := probe(t, m, mediabox.Native)
		there := films(&facts.Facts)
		if len(there) == 0 {
			for _, backend := range backends {
				list, report, _ := engine(t, backend).KeyFrames(t.Context(), m.open(t), mediabox.KeyFrameOptions{})
				if list != nil || report.Reason != mediabox.ReasonNoStream {
					t.Errorf("%v: got %+v, %+v", backend, list, report)
				}
			}
			return
		}
		all, _ := packets(t, m, mediabox.Native)
		best, report := keyFrames(t, m, mediabox.Native, nil)
		again, reportAgain := keyFrames(t, m, mediabox.Wazero, nil)
		if !reflect.DeepEqual(best, again) {
			t.Error("the runners list different key frames")
		}
		if a, b := comparable(report), comparable(reportAgain); !reflect.DeepEqual(a, b) {
			t.Errorf("the reports differ:\nnative %+v\nwazero %+v", a, b)
		}
		t.Logf("%d key frames, from the index: %v, %d of %d bytes in %d requests, %d and %d KiB of memory, %v",
			len(best.Frames), best.FromIndex, report.ReadBytes, m.size, report.Requests,
			report.PeakMemory>>10, reportAgain.PeakMemory>>10, report.Warnings)
		if !slices.Contains(there, best.Stream) {
			t.Errorf("stream %d is no film", best.Stream)
		}
		for _, stream := range there {
			list := best
			if len(there) > 1 {
				list, _ = keyFrames(t, m, mediabox.Native, &stream)
				if again, _ := keyFrames(t, m, mediabox.Wazero, &stream); !reflect.DeepEqual(list, again) {
					t.Errorf("the runners list different key frames of stream %d", stream)
				}
			}
			if stream == list.Stream {
				wantKeyFrames(t, m, &facts.Facts, all, list)
			} else if len(there) > 1 {
				t.Errorf("got stream %d and not %d", list.Stream, stream)
			}
		}
	})
}

// wantKeyFrames compares a list with the packets of its film.
func wantKeyFrames(t *testing.T, m medium, facts *mediabox.Facts, all *mediabox.Packets, list *mediabox.KeyFrames) {
	t.Helper()
	matroska := strings.HasPrefix(facts.Format, "matroska")
	avi, mp4 := facts.Format == "avi", strings.HasPrefix(facts.Format, "mov")
	var clusters, fragments []int64
	if matroska {
		clusters = findClusters(t, m)
	}
	if mp4 {
		fragments = findFragments(t, m)
	}
	origin := time.Duration(0)
	if facts.Start != nil {
		origin = *facts.Start
	}
	var keys []mediabox.KeyFrame
	for _, p := range all.Packets {
		if p.Stream != list.Stream || p.Flags&mediabox.PacketKey == 0 {
			continue
		}
		// Only a list from the header leaves out what is not completely there.
		if slices.Contains(cutOff, m.name) && list.FromIndex && p.Flags&mediabox.PacketCorrupt != 0 {
			continue
		}
		k := mediabox.KeyFrame{Time: p.PTS, Position: p.Position, Fragment: -1}
		if at, _ := slices.BinarySearch(fragments, k.Position); at > 0 {
			k.Fragment = fragments[at-1]
		}
		if k.Time == mediabox.UnknownTicks || avi || mp4 {
			k.Time = p.DTS
		}
		if avi {
			k.Position -= 8 // the head of the chunk
		}
		if at, _ := slices.BinarySearch(clusters, k.Position); at > 0 {
			k.Position = clusters[at-1]
		}
		if k.Time != mediabox.UnknownTicks && usable(k.Time, all.TimeBases[list.Stream], origin) {
			keys = append(keys, k)
		}
	}
	if len(list.Frames) != len(keys) {
		t.Errorf("there are %d key frames, and %d packets are", len(list.Frames), len(keys))
	}
	wrong := 0
	for i := range min(len(list.Frames), len(keys)) {
		got, want := list.Frames[i], keys[i]
		want.Start = duration(want.Time, all.TimeBases[list.Stream]) - origin
		// FFmpeg only knows the last place of a time when it has read on before it gives
		// the packet.
		if matroska && got.Position == -1 &&
			slices.ContainsFunc(keys[i+1:], func(k mediabox.KeyFrame) bool { return k.Time == got.Time }) {
			want.Position = -1
		}
		if at, ok := notMarked[m.name]; ok && i == at {
			want.Position = -1
		}
		if off := got.Start - want.Start; off.Abs() <= time.Microsecond {
			want.Start = got.Start // it was rounded
		}
		if got == want {
			continue
		}
		if wrong++; wrong <= 5 {
			t.Errorf("key frame %d is %+v, and the packet is %+v", i, got, want)
		}
	}
	if wrong > 0 {
		t.Errorf("%d of %d key frames are different", wrong, len(keys))
	}
}

// findClusters returns where the clusters of a Matroska file start, from its elements
// alone. A cluster can lack its size, and then goes on to the next element that cannot
// be in one.
func findClusters(t testing.TB, m medium) []int64 {
	t.Helper()
	const segment, cluster, unknown = 0x18538067, 0x1F43B675, -1
	source := m.open(t)
	// number reads one whose first byte says how long it is. A size is without that mark.
	number := func(at int64, size bool) (int64, int64) {
		b := make([]byte, 8)
		n, err := source.ReadAt(t.Context(), b, at)
		length := bits.LeadingZeros8(b[0]) + 1
		if length > n {
			t.Fatalf("no element at %d of %s: %v", at, m.name, err)
		}
		value := int64(0)
		for _, x := range b[:length] {
			value = value<<8 | int64(x)
		}
		if limit := int64(1) << (7 * length); size {
			if value &= limit - 1; value == limit-1 {
				value = unknown
			}
		}
		return value, at + int64(length)
	}
	var found []int64
	for at := int64(0); at < m.size-1; {
		kind, body := number(at, false)
		size, body := number(body, true)
		if kind == cluster {
			found = append(found, at)
		}
		at = body
		if kind != segment && size != unknown {
			at += size
		}
	}
	return found
}

// findFragments returns where the heads of the fragments of an MP4 file start, from its
// outer boxes alone.
func findFragments(t testing.TB, m medium) []int64 {
	t.Helper()
	source := m.open(t)
	var found []int64
	for at := int64(0); at <= m.size-8; {
		head := make([]byte, 16)
		if n, err := source.ReadAt(t.Context(), head, at); n < 8 {
			t.Fatal(err)
		}
		size := int64(binary.BigEndian.Uint32(head))
		switch size {
		case 0:
			size = m.size - at
		case 1:
			size = int64(binary.BigEndian.Uint64(head[8:]))
		}
		if string(head[4:8]) == "moof" {
			found = append(found, at)
		}
		if size < 8 || size > m.size-at {
			break // it is cut off
		}
		at += size
	}
	return found
}

func duration(at int64, base mediabox.Rational) time.Duration {
	n := new(big.Int).Mul(big.NewInt(at), big.NewInt(int64(base.Num)*int64(time.Second)))
	return time.Duration(n.Quo(n, big.NewInt(int64(base.Den))).Int64())
}

// usable says if the time is at most about 146 years from the start of the file, which is
// all that KeyFrames takes.
func usable(at int64, base mediabox.Rational, origin time.Duration) bool {
	us := new(big.Int).Mul(big.NewInt(at), big.NewInt(int64(base.Num)*1_000_000))
	us.Quo(us, big.NewInt(int64(base.Den))).Sub(us, big.NewInt(origin.Microseconds()))
	return us.CmpAbs(big.NewInt(math.MaxInt64/1000/2)) <= 0
}

// Whether the index is used and how much has to be read depends on the index. The
// numbers of key frames are those that the recipes make, so the end is really there.
func TestKeyFramesFromIndex(t *testing.T) {
	for _, test := range []struct {
		group, name string
		count       int
		index       bool
		// The parts of the file that are read, at least and at most, in percent.
		least, most int64
	}{
		{"long", "long-mp4.mp4", 1440, true, 0, 5},
		{"long", "long-matroska.mkv", 1440, true, 0, 5},
		{"long", "long-avi.avi", 1560, true, 0, 10},
		{"long", "fragments.mp4", 1440, true, 0, 95},
		{"long", "fragments-with-index-in-front.mp4", 1440, true, 0, 20},
		{"files", "index-stops-early.mkv", 30, true, 40, 80},
		{"files", "index-missing.mkv", 30, false, 100, 130},
		{"files", "index-wrong.mkv", 30, false, 100, 150},
		{"files", "avi-index-stops-early.avi", 31, true, 40, 80},
		// These fragments are so small that FFmpeg rarely jumps from one head to the
		// next. Only going through all packets needs the whole file.
		{"files", "fragments-after-samples.mp4", 30, true, 0, 99},
		{"files", "fragments-index-in-front.mp4", 30, true, 0, 99},
		// The file ends inside of the 16th.
		{"files", "mp4-cut-off.mp4", 15, true, 0, 10},
		{"files", "many-key-frames.mkv", 50_000, true, 0, 60},
		{"files", "vob-few-times.vob", 61, false, 100, 150},
		// Each of these has an index that is wrong, or that cannot say what the film has.
		// The key frame is looked for up to the end of the file, before that is read again.
		{"keys", "cues-first-cluster.mkv", 30, false, 100, 250},
		{"keys", "cues-one-cluster-early.mkv", 30, false, 100, 150},
		{"keys", "cues-last-one-early.mkv", 30, false, 100, 150},
		{"keys", "cues-key-frame-not-marked.mkv", 30, false, 100, 150},
		{"keys", "cues-in-seconds.mkv", 6, false, 100, 300},
		{"keys", "cues-clock-restarts.mkv", 30, false, 100, 150},
		{"keys", "cues-clock-restarts-shifted.mkv", 30, false, 100, 150},
		{"keys", "times-repeat.mkv", 4, false, 100, 300},
		{"keys", "times-go-back.mkv", 6, false, 100, 300},
		{"keys", "avi-index-last-too-early.avi", 31, false, 100, 150},
		{"keys", "avi-index-last-too-late.avi", 10, false, 100, 150},
		{"keys", "avi-index-last-off-by-one.avi", 31, false, 100, 150},
		{"keys", "avi-index-off-by-pictures.avi", 31, false, 100, 150},
		{"keys", "mp4-keys-not-listed.mp4", 10, false, 90, 150},
		{"keys", "mp4-keys-listed-as-none.mp4", 10, false, 90, 150},
		// Like Packets, these have the part of the 6th one.
		{"keys", "mp4-keys-not-listed-cut-off.mp4", 6, false, 90, 150},
		{"keys", "mp4-only-key-frames-cut-off.mp4", 6, false, 90, 150},
		{"keys", "mov-only-key-frames-listed-as-none.mov", 96, false, 90, 150},
		{"keys", "mp4-samples-in-another-file.mp4", 0, false, 0, 150},
		// FFmpeg cannot open these with their index.
		{"keys", "fragments-cut-off-in-a-head.mp4", 29, false, 100, 230},
		{"keys", "fragments-too-many-samples.mp4", 15, false, 0, 100},
		// As for the packets, there is no error. With an index, FFmpeg goes on behind the damage.
		{"keys", "fragments-damaged-head-hidden.mp4", 15, false, 0, 100},
		{"keys", "fragments-damaged-head-hidden-with-index.mp4", 27, false, 0, 150},
		// These have one that is right.
		// The module does not expect fragments here, so FFmpeg opens it in another way.
		{"keys", "fragments-unknown-box-in-front.mp4", 30, true, 0, 99},
		{"keys", "fragments-keys-inside.mp4", 30, true, 0, 25},
		{"keys", "fragments-keys-inside-with-sound.mp4", 30, true, 0, 30},
		{"keys", "fragments-sound-in-iamf.mp4", 30, true, 0, 30},
		{"keys", "fragments-times-reordered-later.mp4", 30, true, 0, 99},
		// Only the first one has no time that can be used.
		{"keys", "fragments-start-damaged.mp4", 29, true, 0, 130},
		{"keys", "mov-only-key-frames.mov", 96, true, 0, 100},
		{"keys", "mp4-cut-off-behind-the-keys.mp4", 10, true, 0, 50},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := find(t, test.group, test.name)
			list, report := keyFrames(t, m, mediabox.Native, nil)
			t.Logf("%d of %d bytes in %d requests, %d KiB of memory", report.ReadBytes, m.size, report.Requests, report.PeakMemory>>10)
			if len(list.Frames) != test.count || list.FromIndex != test.index {
				t.Errorf("%d key frames, from the index: %v", len(list.Frames), list.FromIndex)
			}
			if part := 100 * report.ReadBytes / m.size; part < test.least || part > test.most {
				t.Errorf("%d%% of the file were read", part)
			}
		})
	}
}

func fromMemory(data []byte) mediabox.Source {
	source := mediabox.FromReaderAt(bytes.NewReader(data), int64(len(data)))
	source.Extension = ".mp4"
	return source
}

// without turns boxes of this kind into empty ones, so every place stays the same. They
// are outside of all others, or in the head of a fragment.
func without(t *testing.T, data []byte, kind string) []byte {
	t.Helper()
	data = bytes.Clone(data)
	for _, b := range boxes(t, data) {
		if b.kind == kind || b.kind == "moof" {
			head := data[b.start:b.end]
			copy(head, bytes.ReplaceAll(head, []byte(kind), []byte("free")))
		}
	}
	return data
}

// followsPackets checks that the key frames of the first stream are those of its packets,
// and that there are so many.
func followsPackets(t *testing.T, data []byte, count int) *mediabox.KeyFrames {
	t.Helper()
	packets, _, err := engine(t, mediabox.Native).Packets(t.Context(), fromMemory(data),
		mediabox.PacketOptions{Limits: whole(medium{size: int64(len(data))})})
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := engine(t, mediabox.Native).KeyFrames(t.Context(), fromMemory(data), mediabox.KeyFrameOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var keys, listed [][2]int64
	for _, p := range packets.Packets {
		if p.Stream == 0 && p.Flags&mediabox.PacketKey != 0 {
			keys = append(keys, [2]int64{p.DTS, p.Position})
		}
	}
	for _, k := range list.Frames {
		listed = append(listed, [2]int64{k.Time, k.Position})
	}
	if len(keys) != count || !slices.Equal(keys, listed) {
		t.Errorf("%d key frames are listed, and %d packets are some, or they differ", len(listed), len(keys))
	}
	return list
}

// If the length of a head is wrong, FFmpeg finds no data behind it, and takes that for the
// end of the file. It has then added the samples of that head to its index.
func TestKeyFramesWithWrongLength(t *testing.T) {
	sound := read(t, find(t, "keys", "fragments-keys-inside-with-sound.mp4").path)
	hides := []byte(read(t, find(t, "keys", "fragments-damaged-head-hidden-with-index.mp4").path))
	head := only(boxes(t, hides), "moof")[6]
	hides[head.start+bytes.Index(hides[head.start:head.end], []byte("tfhd"))+11] = 1 // repairs it
	for _, test := range []struct {
		name      string
		data      []byte
		count     int // with an index in front of the fragments
		unindexed int
	}{
		{"ends there", []byte(sound), 15, 15},
		// FFmpeg still has a rest of this sound, so it does not end there. It also gives the
		// pictures of the damaged fragment, and goes on behind it if it knows the next place.
		{"goes on", hides, 30, 18},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := bytes.Clone(test.data)
			plain := without(t, data, "sidx")
			head := only(boxes(t, data), "moof")[6]
			for _, d := range [][]byte{data, plain} {
				binary.BigEndian.PutUint32(d[head.start:], uint32(head.end-head.start+8))
			}
			if followsPackets(t, data, test.count).FromIndex || followsPackets(t, plain, test.unindexed).FromIndex {
				t.Error("the list is from the index, which has pictures of the damaged fragment")
			}
		})
	}
}

// An index in front of the fragments (sidx) changes nothing if they say their times,
// whatever is in it. Its places can be wrong, and then the list is not silently shorter.
func TestKeyFramesWithFragmentIndex(t *testing.T) {
	original := []byte(read(t, find(t, "keys", "fragments-keys-inside-with-sound.mp4").path))
	all := boxes(t, original)
	var start []byte
	var fragments [][]byte
	for _, b := range all {
		part := original[b.start:b.end]
		switch b.kind {
		case "ftyp", "moov":
			start = append(start, part...)
		case "moof":
			fragments = append(fragments, slices.Clone(part))
		case "mdat":
			fragments[len(fragments)-1] = append(fragments[len(fragments)-1], part...)
		}
	}
	// Each entry has the size and the duration in milliseconds.
	const film, sound, step, pointsToIndex = 1, 2, 5000, 1 << 31
	var right [][2]uint32
	for _, f := range fragments {
		right = append(right, [2]uint32{uint32(len(f)), step})
	}
	changed := func(change func(i int, entry *[2]uint32)) [][2]uint32 {
		entries := slices.Clone(right)
		for i := range entries {
			change(i, &entries[i])
		}
		return entries
	}
	index := func(track uint32, from, skip int, entries [][2]uint32) []byte {
		b := append(make([]byte, 4), "sidx\x01\x00\x00\x00"...)
		b = binary.BigEndian.AppendUint32(b, track)
		b = binary.BigEndian.AppendUint32(b, 1000)
		b = binary.BigEndian.AppendUint64(b, uint64(from*step))
		b = binary.BigEndian.AppendUint64(b, uint64(skip))
		b = binary.BigEndian.AppendUint32(b, uint32(len(entries)))
		for _, e := range entries {
			b = binary.BigEndian.AppendUint32(b, e[0])
			b = binary.BigEndian.AppendUint32(b, e[1])
			b = binary.BigEndian.AppendUint32(b, 0x90000000) // starts with a key frame
		}
		binary.BigEndian.PutUint32(b, uint32(len(b)))
		return b
	}
	half, last := len(fragments)/2, len(fragments)-1
	rest := slices.Concat(fragments...)
	both := slices.Concat(index(film, 0, len(index(sound, 0, 0, right)), right), index(sound, 0, 0, right))
	var eachOwn []byte
	for i, f := range fragments {
		eachOwn = slices.Concat(eachOwn, index(film, i, 0, right[i:i+1]), f)
	}
	secondHalf := index(film, half, 0, right[half:])
	halves := slices.Concat(index(film, 0, 0, right[:half]), slices.Concat(fragments[:half]...),
		secondHalf, slices.Concat(fragments[half:]...))

	for name, body := range map[string][]byte{
		"of both tracks":  slices.Concat(both, rest),
		"of the film":     slices.Concat(index(film, 0, 0, right), rest),
		"of the sound":    slices.Concat(index(sound, 0, 0, right), rest),
		"of no track":     slices.Concat(index(9, 0, 0, right), rest),
		"stops early":     slices.Concat(index(film, 0, 0, right[:half]), rest),
		"one entry":       slices.Concat(index(film, 0, 0, [][2]uint32{{uint32(len(rest)), 60_000}}), rest),
		"for each half":   halves,
		"for each one":    eachOwn,
		"entries too few": slices.Concat(index(film, 0, len(fragments[0]), right[1:]), rest),
		// The sum of the sizes is still right, so FFmpeg takes the index for a complete one.
		"into the middle of fragments": slices.Concat(index(film, 0, 0, changed(func(i int, e *[2]uint32) {
			if i < last {
				e[0] += uint32(5000 * (1 - 2*(i%2)))
			} else {
				e[0] += uint32(-5000 * (last % 2))
			}
		})), rest),
		"behind the end": slices.Concat(index(film, 0, 0, changed(func(_ int, e *[2]uint32) { e[0] *= 3 })), rest),
		"wrong times":    slices.Concat(index(film, 99, 0, changed(func(i int, e *[2]uint32) { e[1] = uint32(i % 3) })), rest),
	} {
		t.Run(name, func(t *testing.T) {
			data := slices.Concat(start, body)
			limits := mediabox.Limits{ReadBytes: int64(len(data)) * 3 / 10}
			want, _, err := engine(t, mediabox.Native).KeyFrames(t.Context(), fromMemory(without(t, data, "sidx")), mediabox.KeyFrameOptions{})
			if err != nil || len(want.Frames) != 30 {
				t.Fatalf("without the index: %+v, %v", want, err)
			}
			for _, backend := range backends {
				// A part of the file is enough, and the times do not come from the index.
				got, report, err := engine(t, backend).KeyFrames(t.Context(), fromMemory(data), mediabox.KeyFrameOptions{Limits: limits})
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%v: got %+v, %v, %+v", backend, got, err, report)
				}
			}

			// If the fragments do not say their times, FFmpeg can take those of the index.
			data = without(t, data, "tfdt")
			followsPackets(t, data, 30)
		})
	}

	// FFmpeg opens no file with an index that points to others, so no job gives anything.
	t.Run("points to others", func(t *testing.T) {
		first := index(film, 0, 0, [][2]uint32{
			{pointsToIndex | uint32(len(secondHalf)), 30_000}, {pointsToIndex | uint32(len(secondHalf)), 30_000},
		})
		data := slices.Concat(start, first, halves)
		_, report, _ := engine(t, mediabox.Native).Packets(t.Context(), fromMemory(data), mediabox.PacketOptions{})
		list, again, _ := engine(t, mediabox.Native).KeyFrames(t.Context(), fromMemory(data), mediabox.KeyFrameOptions{})
		if list != nil || again.Reason != mediabox.ReasonUnsupported || report.Reason != again.Reason {
			t.Errorf("got %+v, %+v, and for the packets %+v", list, again, report)
		}
	})
}

// A caller can choose the film, and gets an error if the stream is none.
func TestKeyFramesOfAStream(t *testing.T) {
	two := find(t, "files", "ts-two-programmes.ts")
	for stream, want := range map[int]mediabox.Reason{
		0: "", 1: mediabox.ReasonNoStream, 2: "", 4: mediabox.ReasonNoStream, 255: mediabox.ReasonNoStream,
	} {
		for _, backend := range backends {
			list, report, err := engine(t, backend).KeyFrames(t.Context(), two.open(t), mediabox.KeyFrameOptions{Stream: &stream})
			if report.Reason != want || (list != nil) != (want == "") || list != nil && list.Stream != stream {
				t.Errorf("%v: stream %d: got %+v, %v", backend, stream, list, err)
			}
		}
	}
	sound := wave(1)
	list, report, err := engine(t, mediabox.Native).KeyFrames(t.Context(),
		mediabox.FromReaderAt(bytes.NewReader(sound), int64(len(sound))), mediabox.KeyFrameOptions{})
	if list != nil || report.Reason != mediabox.ReasonNoStream {
		t.Errorf("only sound: got %+v, %v", list, err)
	}
	cover := find(t, "files", "sound-with-cover.m4a")
	for _, stream := range []*int{nil, new(1)} {
		list, report, err := engine(t, mediabox.Native).KeyFrames(t.Context(), cover.open(t), mediabox.KeyFrameOptions{Stream: stream})
		if list != nil || report.Reason != mediabox.ReasonNoStream {
			t.Errorf("a cover: got %+v, %v", list, err)
		}
	}
}

// A run that a limit ends returns nothing until the index was compared with the file,
// and then always the first key frames of the whole list. Without an index, the first
// request can be enough for a list.
func TestKeyFramesOfPart(t *testing.T) {
	for _, test := range []struct {
		group, name string
		indexed     int // so many come at once, from the index
	}{
		{"files", "index-stops-early.mkv", 15},
		{"files", "avi-index-stops-early.avi", 15},
		{"keys", "fragments-keys-inside.mp4", 30},
		{"files", "index-missing.mkv", 0},
		// This one is opened twice.
		{"keys", "fragments-cut-off-in-a-head.mp4", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			m, indexed := find(t, test.group, test.name), test.indexed
			all, report := keyFrames(t, m, mediabox.Native, nil)
			nothing, before := 0, 0
			for requests := int64(1); requests < report.Requests; requests++ {
				list, report, err := engine(t, mediabox.Native).KeyFrames(t.Context(), m.open(t),
					mediabox.KeyFrameOptions{Limits: mediabox.Limits{Requests: requests}})
				if report.Reason != mediabox.ReasonRequests {
					t.Fatalf("%d requests: %v", requests, err)
				}
				if list == nil {
					nothing++
					if before > 0 {
						t.Errorf("%d requests give no list, and fewer do", requests)
					}
					continue
				}
				got := len(list.Frames)
				if got < max(before, indexed) || got > len(all.Frames) || !slices.Equal(list.Frames, all.Frames[:got]) ||
					list.Stream != all.Stream || list.FromIndex != all.FromIndex {
					t.Errorf("%d requests: %d key frames that are not the first ones, after %d", requests, got, before)
				}
				before = got
			}
			t.Logf("%d of %d limits give no list, and the last one gives %d of %d key frames", nothing, report.Requests-1, before, len(all.Frames))
			if indexed > 0 && nothing == 0 || before == 0 || before <= indexed && indexed < len(all.Frames) {
				t.Errorf("the run did not end in both parts")
			}
		})
	}
	t.Run("output", func(t *testing.T) {
		t.Parallel()
		m := find(t, "files", "many-key-frames.mkv")
		all, _ := keyFrames(t, m, mediabox.Native, nil)
		const output = 100_000
		list, report, err := engine(t, mediabox.Native).KeyFrames(t.Context(), m.open(t),
			mediabox.KeyFrameOptions{Limits: mediabox.Limits{Output: output}})
		if report.Reason != mediabox.ReasonOutput || list == nil {
			t.Fatalf("got %v", err)
		}
		if got := len(list.Frames); got > output/32 || got < output/32-2*128 || !slices.Equal(list.Frames, all.Frames[:got]) {
			t.Errorf("got %d key frames", got)
		}
	})
}
