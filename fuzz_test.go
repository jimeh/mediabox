package mediabox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

// FuzzProgram lets a native program write any bytes. Every run has to end with a
// reason, and within its limits.
func FuzzProgram(f *testing.F) {
	hello := frame(wire.KindHello, wire.Hello{Version: wire.Version, InitialPages: 1}.Encode())
	read := frame(wire.KindRead, wire.Read{Offset: 1, Length: 5}.Encode())
	record := frame(wire.KindRecord, append([]byte{byte(wire.RecordFile)}, `{"format":"avi","streams":0,"chapters":0}`...))
	warning := frame(wire.KindWarn, []byte("\x18a\x00b"))
	end := frame(wire.KindEnd, wire.End{PeakPages: 1}.Encode())
	var all []byte
	for _, part := range [][]byte{hello, read, record, warning, end} {
		all = append(all, part...)
		f.Add(all)
	}
	all = hello
	for _, e := range append([]entry{headerPart(0, 3, "ab"), headerPart(0, 3, "c"), headerPart(1, 1<<20, "")}, dataStreams(2)...) {
		all = append(all, frame(wire.KindRecord, append([]byte{byte(e.kind)}, e.data...))...)
	}
	f.Add(append(all, end...))
	f.Fuzz(func(t *testing.T, output []byte) {
		// It reads the first frame and the answers, and writes at the same time.
		peer := func(in io.Reader, out io.Writer) int {
			go func() { _, _ = io.Copy(io.Discard, in) }()
			if _, err := out.Write(output); err != nil {
				return 3
			}
			return 0
		}
		runner := &nativeRunner{
			start: func(context.Context) (process, error) { return startPiped(peer), nil },
			free:  func() error { return nil },
		}
		e := ready{runner: runner, backend: Native, pages: 1}.engine(nil)
		limits := Limits{Requests: 3, ReadBytes: 20, Output: 1000}
		probe, report, err := e.Probe(t.Context(), scriptSource(oneStream), ProbeOptions{Limits: limits, Tags: true, CodecHeaders: true})
		var of *Error
		if (probe == nil) != errors.As(err, &of) || of != nil && of.Reason != report.Reason {
			t.Errorf("got %+v, %+v, %v", probe, report, err)
		}
		if probe != nil {
			if len(probe.CodecHeaders) != len(probe.Facts.Streams) {
				t.Errorf("%d codec headers for %d streams", len(probe.CodecHeaders), len(probe.Facts.Streams))
			}
			wantValid(t, probe.CodecHeaders)
		}
		if report.Requests > 3 || report.ReadBytes > 20 || report.OutputBytes > 1000 {
			t.Errorf("the limits did not hold: %+v", report)
		}
	})
}

// wantValid fails the test unless each codec header is whole, or is left out because
// of a limit.
func wantValid(t testing.TB, headers []CodecHeader) {
	t.Helper()
	total := 0
	for i, h := range headers {
		want := h.Size
		if h.Size > wire.MaxCodecHeader || h.Size > wire.MaxCodecHeaders-total {
			want = 0
		}
		if h.Size < 0 || len(h.Data) != want || (h.Data == nil) != (want == 0) {
			t.Errorf("codec header %d has %d bytes and the size %d, after %d bytes", i, len(h.Data), h.Size, total)
		}
		total += len(h.Data)
	}
}

// FuzzRecords gives any record to a job that has begun.
func FuzzRecords(f *testing.F) {
	f.Add(uint8(wire.RecordStream), []byte(`{"index":0,"kind":"video","video":{"width":1,"mastering":{"white":[[1,2],[3,4]]}}}`))
	f.Add(uint8(wire.RecordStream), []byte(`{"index":0,"kind":"audio","time_base":[1,2],"start_us":-1,"audio":{"layout":"mono"}}`))
	f.Add(uint8(wire.RecordChapter), []byte(`{"index":0,"start_us":1,"end_us":2}`))
	f.Add(uint8(wire.RecordFileTags), []byte(`{"tags":[["a","b"]]}`))
	f.Add(uint8(wire.RecordTimeBase), timeBase(1, 1, 25))
	f.Add(uint8(wire.RecordPackets), packet(0, 1, 5))
	for _, e := range []entry{
		headerPart(1, 0, ""), headerPart(1, 1<<20, ""), headerPart(1, 2, "ab"), headerPart(1, 1<<18, "a"),
		headerPart(0, 5, "cde"), headerPart(0, 5, "c"),
		keyFramesFrom(1, 1), keyFrames(keyFrame(5, 1, 99)), keyFrames(keyFrame(-5, 1, -1), keyFrame(0, 0, 100)),
		partOf(0, 2),
		{wire.RecordMedia, string(goodFragment(10))},
		{wire.RecordMedia, string(movieHeader(1, 3))},
		partEnd(2, 1, -time.Second),
	} {
		f.Add(uint8(e.kind), []byte(e.data))
	}
	f.Fuzz(func(t *testing.T, kind uint8, data []byte) {
		probe := newRecords(wire.JobProbe, wire.FlagTags)
		if err := probe.add(wire.RecordFile, []byte(`{"format":"avi","streams":1,"chapters":1}`)); err != nil {
			t.Fatal(err)
		}
		if probe.add(wire.RecordKind(kind), data) == nil {
			for _, s := range probe.facts.Streams {
				if (s.Kind == KindVideo) != (s.Video != nil) || (s.Kind == KindAudio) != (s.Audio != nil) ||
					!names(s.Codec, s.Profile) || s.TimeBase.Den < 0 {
					t.Errorf("accepted %+v", s)
				}
			}
		}
		// The next header, and the rest of one.
		for _, begun := range []entry{headerPart(0, 2, "ab"), headerPart(0, 5, "ab")} {
			headers := newRecords(wire.JobProbe, wire.FlagCodecHeaders)
			if err := headers.add(begun.kind, []byte(begun.data)); err != nil {
				t.Fatal(err)
			}
			if headers.add(wire.RecordKind(kind), data) == nil &&
				addAll(headers, dataStreams(len(headers.codecHeaders))) == nil {
				wantValid(t, headers.codecHeaders)
			}
		}
		packets := newRecords(wire.JobPackets, 0)
		if err := packets.add(wire.RecordTimeBase, timeBase(0, 1, 25)); err != nil {
			t.Fatal(err)
		}
		if packets.add(wire.RecordKind(kind), data) == nil {
			for _, p := range packets.packets.Packets {
				if p.Stream != 0 {
					t.Errorf("accepted %+v", p)
				}
			}
		}
		keys := newKeyFrameRecords(nil, 100)
		from := keyFramesFrom(1, 0)
		if err := keys.add(from.kind, []byte(from.data)); err != nil {
			t.Fatal(err)
		}
		if keys.add(wire.RecordKind(kind), data) == nil {
			for _, k := range keys.keyFrames.Frames {
				if k.Position < -1 || k.Position >= 100 || k.Time == UnknownTicks || k.Start%time.Microsecond != 0 {
					t.Errorf("accepted %+v", k)
				}
			}
		}
		// A part that has not begun, and one that has.
		for _, begun := range []bool{false, true} {
			segment := newPartRecords(wire.JobSegment, Tracks{Sound: []int{2}}, nil)
			if part := partOf(0, 2); begun {
				if err := segment.add(part.kind, []byte(part.data)); err != nil {
					t.Fatal(err)
				}
			}
			if segment.add(wire.RecordKind(kind), data) != nil {
				continue
			}
			if media := segment.checked(); len(media) > 0 && (!begun || !bytes.HasPrefix(data, media)) {
				t.Errorf("returned %d bytes of media that were not checked", len(media))
			}
			if part := segment.part; part != nil && (part.Tracks.Film == nil || part.Refused < 0 || part.Start > 0 || part.Start < -time.Minute || len(part.Tracks.Sound) > 1) {
				t.Errorf("accepted %+v", part)
			}
		}
	})
}

// FuzzCodecs reads the names of codecs from anything in place of a moov, and of the boxes in a
// sample entry. Their characters cannot end a text or a list in a playlist.
func FuzzCodecs(f *testing.F) {
	for _, c := range namedCodecs {
		f.Add(c.entry[boxHead:])
		f.Add(describedTrack(1, c.entry))
		f.Add(slices.Concat(describedTrack(3, c.entry), describedTrack(1, c.entry)))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		codecs := codecsOf(data, filmTracks)
		if len(codecs) != 2 || codecs[0].Stream != 0 || codecs[1].Stream != 2 {
			t.Errorf("got %+v", codecs)
		}
		for _, entry := range []string{"avc1", "hvc1", "dvh1", "av01", "vp09"} {
			codec, supplemental := nameFilm(entry, data)
			codecs = append(codecs, TrackCodec{Codec: codec, Supplemental: supplemental})
		}
		for _, entry := range []string{"mp4a", "ac-3", "ec-3", "Opus", "fLaC"} {
			codecs = append(codecs, TrackCodec{Codec: nameSound(entry, data)})
		}
		for _, c := range codecs {
			if !codecName.MatchString(c.Codec) || !codecName.MatchString(c.Supplemental) ||
				c.Codec == "" && c.Supplemental != "" {
				t.Errorf("got %+v", c)
			}
		}
	})
}

var codecName = regexp.MustCompile(`^[A-Za-z0-9./-]{0,64}$`)
