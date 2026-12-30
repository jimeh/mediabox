package mediabox

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

// Both runners have to end every run for the same reason, and count the same.
func TestRunnersAgree(t *testing.T) {
	native := newTestEngine(t, Config{Program: testbed.Program(t, "script")}, builtFiles{})
	wazero := newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)})

	var script testbed.Script
	small := Limits{Memory: 4 << 20}
	for _, test := range []struct {
		name   string
		script testbed.Script
		limits Limits
		reason Reason
		code   int32
	}{
		{"a result", oneStream, Limits{}, "", 0},
		{"no records", script, Limits{}, ReasonProtocol, 0},
		{"a result and an error", oneStream.Code(-1), Limits{}, ReasonFailed, -1},
		{"a positive code", oneStream.Code(1), Limits{}, ReasonProtocol, 0},
		{"damaged", script.Code(codeInvalidData), Limits{}, ReasonInvalid, codeInvalidData},
		{"no demuxer", script.Code(codeNoDemuxer), Limits{}, ReasonUnsupported, codeNoDemuxer},
		{"no memory", script.Grow().Code(codeNoMemory), small, ReasonMemory, codeNoMemory},
		{"a trap after no memory", script.Grow().Trap(), small, ReasonMemory, 0},
		{"no memory, but a result", oneStream.Grow(), small, "", 0},
		{"a trap", script.Trap(), Limits{}, ReasonTrap, 0},
		{"a call without end", script.Depth(), Limits{}, ReasonTrap, 0},
		{"a read to outside of the memory", script.ReadOutside(), Limits{}, ReasonTrap, 0},
		{"a record from outside of the memory", script.RecordOutside(), Limits{}, ReasonTrap, 0},
		{"a warning from outside of the memory", script.WarnOutside(), Limits{}, ReasonTrap, 0},
		{"the same read after no memory", script.Grow().ReadOutside(), small, ReasonMemory, 0},
		{"the same record after no memory", script.Grow().RecordOutside(), small, ReasonMemory, 0},
		{"the same warning after no memory", script.Grow().WarnOutside(), small, ReasonMemory, 0},
		{"a negative offset", script.Read(-1, 1), Limits{}, ReasonOutside, 0},
		{"the largest offset", script.Read(1<<63-1, 1), Limits{}, ReasonOutside, 0},
		{"one byte after the end", script.Read(0, 14), Limits{}, ReasonOutside, 0},
		{"no byte", script.Read(0, 0), Limits{}, ReasonOutside, 0},
		{"too many requests", script.Read(0, 1).Again(), Limits{Requests: 7}, ReasonRequests, 0},
		{"too many bytes", script.Read(0, 10).Again(), Limits{ReadBytes: 100}, ReasonBytes, 0},
		{"too many warnings", script.Warn(24, "", "the index is missing").Again(), Limits{Output: 1000}, ReasonOutput, 0},
		{"too many records", script.Record(wire.RecordFile, strings.Repeat("x", 500)), Limits{Output: 500}, ReasonOutput, 0},
		{"a record of an unknown kind", oneStream.Record(99, "{}"), Limits{}, ReasonProtocol, 0},
		{"packets without being asked", oneStream.Record(wire.RecordPackets, ""), Limits{}, ReasonProtocol, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var reports []Report
			var probes []*Probe
			for _, e := range []*Engine{native, wazero} {
				probe, report, err := e.Probe(t.Context(), scriptSource(test.script), ProbeOptions{Limits: test.limits})
				wantReason(t, test.reason, report, err)
				if report.FFmpegCode != test.code {
					t.Errorf("%v has code %d, want %d", e.Backend(), report.FFmpegCode, test.code)
				}
				if report.Total != report.Work+report.Storage {
					t.Errorf("%v: total %v, work %v, storage %v", e.Backend(), report.Total, report.Work, report.Storage)
				}
				if e == wazero && report.PeakMemory < 8*wire.PageSize {
					t.Errorf("wazero has a peak of %d", report.PeakMemory)
				}
				reports, probes = append(reports, report), append(probes, probe)
			}
			if reports[0].PeakMemory == -1 {
				reports[1].PeakMemory = -1
			}
			for i := range reports {
				reports[i].Backend, reports[i].Version = 0, Version{}
				reports[i].Total, reports[i].Work, reports[i].Storage = 0, 0, 0
			}
			if !reflect.DeepEqual(reports[0], reports[1]) {
				t.Errorf("the reports differ:\n%+v\n%+v", reports[0], reports[1])
			}
			if !reflect.DeepEqual(probes[0], probes[1]) {
				t.Errorf("the results differ:\n%+v\n%+v", probes[0], probes[1])
			}
		})
	}
}

// Both runners return the same codec headers, and nothing of one that is not
// complete. Its text is in nothing else that they return.
func TestRunnersAgreeOnCodecHeaders(t *testing.T) {
	native := newTestEngine(t, Config{Program: testbed.Program(t, "script")}, builtFiles{})
	wazero := newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)})

	const secret = "Holiday 2019"
	const data = "\x00\xff\xfe" + secret + "\x00"
	add := func(s testbed.Script, entries ...entry) testbed.Script {
		for _, e := range entries {
			s = s.Record(e.kind, e.data)
		}
		return s
	}
	const size = uint32(len(data))
	begun := add(nil, headerPart(0, size, data[:len(data)-1]))
	whole := add(begun, headerPart(0, size, data[len(data)-1:]),
		headerPart(1, wire.MaxCodecHeader+1, ""), headerPart(2, 0, ""))
	want := []CodecHeader{{len(data), []byte(data)}, {Size: wire.MaxCodecHeader + 1}, {}}

	for _, test := range []struct {
		name   string
		script testbed.Script
		limits Limits
		reason Reason
	}{
		{"a result", add(whole, dataStreams(3)...), Limits{}, ""},
		{"an error", begun.Code(codeInvalidData), Limits{}, ReasonInvalid},
		{"a trap", begun.Trap(), Limits{}, ReasonTrap},
		{"no more output", whole, Limits{Output: 40}, ReasonOutput},
		{"the end", begun, Limits{}, ReasonProtocol},
		{"no answer", add(nil, dataStreams(1)...), Limits{}, ReasonProtocol},
		{"text as another record", begun.Record(wire.RecordFile, secret), Limits{}, ReasonProtocol},
		{"more than is missing", add(begun, headerPart(0, size, data)), Limits{}, ReasonProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, e := range []*Engine{native, wazero} {
				probe, report, err := e.Probe(t.Context(), scriptSource(test.script),
					ProbeOptions{Limits: test.limits, CodecHeaders: true})
				wantReason(t, test.reason, report, err)
				if (probe != nil) != (test.reason == "") {
					t.Fatalf("%v: got the result %+v", e.Backend(), probe)
				}
				if probe != nil && !reflect.DeepEqual(probe.CodecHeaders, want) {
					t.Errorf("%v: got %+v, want %+v", e.Backend(), probe.CodecHeaders, want)
				}
				said := fmt.Sprintf("%+v", report)
				for ; err != nil; err = unwrap(err) {
					said += fmt.Sprintf(" %v", err)
				}
				if strings.Contains(said, "Holiday") {
					t.Errorf("%v: got %s", e.Backend(), said)
				}
			}
		})
	}
}

// The time limit ends a module that computes and never asks for anything.
func TestLoop(t *testing.T) {
	for _, e := range []*Engine{
		newTestEngine(t, Config{Program: testbed.Program(t, "script")}, builtFiles{}),
		newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)}),
	} {
		t.Run(e.Backend().String(), func(t *testing.T) {
			// The start of a process counts as work. On a slow computer, the limit
			// can end the run before the loop, which begins after one request.
			for work := 100 * time.Millisecond; ; work *= 2 {
				source := scriptSource(testbed.Script(nil).Loop())
				probe, report, err := e.Probe(t.Context(), source, ProbeOptions{Limits: Limits{Work: work}})
				wantReason(t, ReasonWork, report, err)
				if probe != nil || report.Requests > 1 {
					t.Fatalf("got %+v after %d requests", probe, report.Requests)
				}
				if report.Requests == 1 {
					return
				}
				if work > 10*time.Second {
					t.Fatalf("the loop did not begin within %v", work)
				}
			}
		})
	}
}

// The caller cancels while its storage returns all bytes, and nobody has told the
// run yet.
func TestCancelDuringAGoodRead(t *testing.T) {
	for _, e := range []*Engine{
		newTestEngine(t, Config{Program: testbed.Program(t, "script")}, builtFiles{}),
		newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)}),
	} {
		for name, script := range map[string]testbed.Script{
			"the last one": oneStream, "one of many": testbed.Script(nil).Read(0, 1).Again(),
		} {
			t.Run(e.Backend().String()+"/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				source := scriptSource(script)
				read := source.ReadAt
				source.ReadAt = func(ctx context.Context, p []byte, off int64) (int, error) {
					cancel()
					return read(ctx, p, off)
				}
				probe, report, err := e.Probe(lateContext{ctx}, source, ProbeOptions{})
				wantReason(t, ReasonCanceled, report, err)
				if probe != nil || report.Requests != 1 {
					t.Errorf("got %+v after %d requests", probe, report.Requests)
				}
			})
		}
	}
}

// When a limit or damage ends the list, the caller still gets what came before.
func TestPacketsUntilAnError(t *testing.T) {
	record := string(timeBase(0, 1, 1000)) // before the packets
	packets := string(packet(0, 1, 5)) + string(packet(0, 16, UnknownTicks))
	want := []Packet{
		{Stream: 0, Flags: PacketKey, PTS: 5, DTS: 5, Duration: 1, Position: -1, Size: 7},
		{Stream: 0, Flags: PacketDisposable, PTS: UnknownTicks, DTS: UnknownTicks, Duration: 1, Position: -1, Size: 7},
	}
	e := pipedEngine(t, testbed.Serve)
	script := testbed.Script(nil).Record(wire.RecordTimeBase, record).Record(wire.RecordPackets, packets)
	for _, test := range []struct {
		name   string
		script testbed.Script
		limits Limits
		reason Reason
		want   bool
	}{
		{"to the end", script, Limits{}, "", true},
		{"output", script.Record(wire.RecordPackets, packets), Limits{Output: 150}, ReasonOutput, true},
		{"damaged", script.Code(codeInvalidData), Limits{}, ReasonInvalid, true},
		{"a trap", script.Trap(), Limits{}, ReasonTrap, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, report, err := e.Packets(t.Context(), scriptSource(test.script), PacketOptions{Limits: test.limits})
			wantReason(t, test.reason, report, err)
			if (got != nil) != test.want {
				t.Fatalf("got %+v", got)
			}
			if got != nil && (!slices.Equal(got.Packets, want) || !slices.Equal(got.TimeBases, []Rational{{1, 1000}})) {
				t.Errorf("got %+v", got)
			}
		})
	}
}

// Nothing that a file or a module can choose may get into a report or into the
// text of an error.
func TestReportHasNoTextOfTheFile(t *testing.T) {
	const secret = "Holiday 2019"
	e := newTestEngine(t, Config{Backend: Wazero}, builtFiles{module: file(testbed.Guest)})
	script := testbed.Script(nil).
		Warn(24, "demuxer", "the packet %d is damaged").
		Warn(24, "demuxer", "the packet %d is damaged\n").
		Warn(16, "", "the index is missing").
		Warn(24, "demuxer", secret).
		Warn(24, secret, "the index is missing").
		// Parts of constants, which could spell anything.
		Warn(24, "demuxer", "the ").
		Warn(24, "demuxer", "m").
		Warn(24, "de", "the index is missing").
		// The names of the module's functions, which are not in its data.
		Warn(24, "demuxer", "mediabox").
		Warn(24, "demuxer", "memory")
	for name, script := range map[string]testbed.Script{
		"a record that is no JSON":   script.Record(wire.RecordFile, secret),
		"a record with another name": script.Record(wire.RecordFile, `{"`+secret+`":1}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, report, err := e.Probe(t.Context(), scriptSource(script), ProbeOptions{})
			wantReason(t, ReasonProtocol, report, err)
			want := []Warning{
				{24, "demuxer", "the packet %d is damaged", 2},
				{16, "", "the index is missing", 1},
			}
			if !slices.Equal(report.Warnings, want) || report.DroppedWarnings != 7 {
				t.Errorf("got %+v and %d dropped", report.Warnings, report.DroppedWarnings)
			}
			for ; err != nil; err = unwrap(err) {
				if strings.Contains(err.Error(), "Holiday") {
					t.Errorf("the error is %q", err)
				}
			}
		})
	}
}

func unwrap(err error) error {
	if e, ok := err.(interface{ Unwrap() error }); ok {
		return e.Unwrap()
	}
	return nil
}
