package mediabox

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimeh/mediabox/internal/testbed"
)

// The hostile module does what the size of the file says. Both runners have to
// end each of these runs for the right reason.
func TestHostileModule(t *testing.T) {
	t.Parallel()
	module, program := testbed.HostileModule(t), testbed.HostileProgram(t)
	files := builtFiles{module: file(module), program: file(program)}
	// Every part of it has a character that no technical name can have.
	text := strings.Repeat("Zebra!", 10)

	for _, backend := range []Backend{Native, Wazero} {
		e := newTestEngine(t, Config{Backend: backend}, files)
		for i, want := range []Reason{
			1:  ReasonWork,     // loops for ever
			2:  ReasonMemory,   // takes all memory
			3:  ReasonOutside,  // reads after the end
			4:  ReasonTrap,     // reads to outside of its memory
			5:  ReasonTrap,     // writes a record from outside of its memory
			6:  ReasonOutput,   // writes records for ever
			7:  ReasonOutput,   // warns for ever
			8:  ReasonProtocol, // writes records in the wrong order
			9:  ReasonProtocol, // names a stream that is too large
			10: ReasonProtocol, // writes broken JSON
			12: ReasonTrap,     // calls itself for ever
			13: ReasonTrap,     // runs "unreachable"
			14: ReasonOutside,  // reads at a negative offset
			15: ReasonOutside,  // reads 1 MiB at once
			16: "",             // works
			17: ReasonRequests, // reads the start for ever
			18: ReasonProtocol, // returns no records
			19: ReasonProtocol, // uses text of the file as a name
		} {
			if i == 0 || i == 11 {
				continue
			}
			t.Run(fmt.Sprintf("%v/%d", backend, i), func(t *testing.T) {
				// The output is less than a single one of its large records.
				limits := Limits{Memory: 64 << 20, Output: 60_000}
				if want == ReasonWork {
					limits.Work = time.Second
				}
				probe, report, err := e.Probe(
					t.Context(), FromReaderAt(strings.NewReader(text), int64(i)), ProbeOptions{Limits: limits, Tags: true})
				wantReason(t, want, report, err)
				if (probe != nil) != (want == "") {
					t.Errorf("got the result %+v", probe)
				}
			})
		}
		t.Run(fmt.Sprintf("%v/11", backend), func(t *testing.T) {
			// It warns with text of the file. How it goes on does not matter.
			_, report, err := e.Probe(t.Context(), FromReaderAt(strings.NewReader(text), 11), ProbeOptions{})
			if all := fmt.Sprintf("%+v %v", report, err); strings.Contains(all, "Zebra") || report.DroppedWarnings == 0 {
				t.Errorf("got %s", all)
			}
		})
		t.Run(fmt.Sprintf("%v/parameters", backend), func(t *testing.T) {
			// It wants the parameters outside of its memory. Only this job has some.
			got, report, err := e.KeyFrames(t.Context(), FromReaderAt(strings.NewReader(text), 16), KeyFrameOptions{})
			wantReason(t, ReasonTrap, report, err)
			if got != nil || report.Requests != 0 {
				t.Errorf("got %+v, %+v", got, report)
			}
		})
		t.Run(fmt.Sprintf("%v/healthy again", backend), func(t *testing.T) {
			_, report, err := e.Probe(t.Context(), FromReaderAt(strings.NewReader(text), 16), ProbeOptions{})
			wantReason(t, "", report, err)
		})
	}
}
