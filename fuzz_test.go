package mediabox

import (
	"context"
	"errors"
	"io"
	"testing"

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
		probe, report, err := e.Probe(t.Context(), scriptSource(oneStream), ProbeOptions{Limits: limits, Tags: true})
		var of *Error
		if (probe == nil) != errors.As(err, &of) || of != nil && of.Reason != report.Reason {
			t.Errorf("got %+v, %+v, %v", probe, report, err)
		}
		if report.Requests > 3 || report.ReadBytes > 20 || report.OutputBytes > 1000 {
			t.Errorf("the limits did not hold: %+v", report)
		}
	})
}

// FuzzRecords gives any record to a job that has begun.
func FuzzRecords(f *testing.F) {
	f.Add(uint8(wire.RecordStream), []byte(`{"index":0,"kind":"video","video":{"width":1,"mastering":{"white":[[1,2],[3,4]]}}}`))
	f.Add(uint8(wire.RecordStream), []byte(`{"index":0,"kind":"audio","time_base":[1,2],"start_us":-1,"audio":{"layout":"mono"}}`))
	f.Add(uint8(wire.RecordChapter), []byte(`{"index":0,"start_us":1,"end_us":2}`))
	f.Add(uint8(wire.RecordFileTags), []byte(`{"tags":[["a","b"]]}`))
	f.Add(uint8(wire.RecordTimeBase), timeBase(1, 1, 25))
	f.Add(uint8(wire.RecordPackets), packet(0, 1, 5))
	f.Fuzz(func(t *testing.T, kind uint8, data []byte) {
		probe := newRecords(wire.JobProbe, true)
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
		packets := newRecords(wire.JobPackets, false)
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
	})
}
