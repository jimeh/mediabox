package mediabox

import (
	"bytes"
	"context"
	"io"
	"testing"
	"testing/synctest"

	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
)

func frame(kind wire.Kind, payload []byte) []byte {
	var b bytes.Buffer
	if err := wire.WriteFrame(&b, kind, payload); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// says returns a program that writes these bytes and ends with a code.
func says(code int, frames ...[]byte) testbed.Peer {
	return func(in io.Reader, out io.Writer) int {
		if _, err := io.CopyN(io.Discard, in, wire.HeaderSize+40); err != nil {
			return 3
		}
		for _, frame := range frames {
			if _, err := out.Write(frame); err != nil {
				return 3
			}
		}
		return code
	}
}

func TestProgramThatBreaksTheProtocol(t *testing.T) {
	hello := frame(wire.KindHello, wire.Hello{Version: wire.Version, InitialPages: 1}.Encode())
	end := frame(wire.KindEnd, wire.End{PeakPages: 1}.Encode())
	record := func(kind wire.RecordKind, data string) []byte {
		return frame(wire.KindRecord, append([]byte{byte(kind)}, data...))
	}
	result := record(wire.RecordFile, `{"format":"avi","streams":0,"chapters":0}`)

	for _, test := range []struct {
		name string
		peer testbed.Peer
		want Reason
	}{
		{"nothing wrong", says(0, hello, result, end), ""},
		{"a result and a crash", says(1, hello, result, end), ReasonCrash},
		{"a crash", says(1, hello, result), ReasonCrash},
		{"a crash inside a frame", says(1, hello, result[:9]), ReasonCrash},
		{"no end", says(0, hello, result), ReasonProtocol},
		{"half an end", says(0, hello, result, end[:9]), ReasonProtocol},
		{"nothing", says(0), ReasonProtocol},
		{"no hello", says(0, result, end), ReasonProtocol},
		{"two hellos", says(0, hello, hello, result, end), ReasonProtocol},
		{"two ends", says(0, hello, result, end, end), ReasonProtocol},
		{"a byte after the end", says(0, hello, result, end, []byte{0}), ReasonProtocol},
		{"a frame of the host", says(0, hello, frame(wire.KindData, nil), result, end), ReasonProtocol},
		{"an unknown frame", says(0, hello, []byte("X\x00\x00\x00\x00")), ReasonProtocol},
		{"a frame of 4 GiB", says(0, hello, []byte("O\xff\xff\xff\xff")), ReasonProtocol},
		{"too much memory", says(0, hello, result, frame(wire.KindEnd, wire.End{PeakPages: wire.MaxPages}.Encode())), ReasonProtocol},
		{"text that is not a protocol", says(0, []byte("usage: program [options]\n")), ReasonProtocol},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := &nativeRunner{
					start: func(context.Context) (process, error) { return startPiped(test.peer), nil },
					free:  func() error { return nil },
				}
				e := cleanUp(t, ready{runner: runner, backend: Native, pages: 1}.engine(nil))
				_, report, err := e.Probe(t.Context(), scriptSource(oneStream), ProbeOptions{})
				wantReason(t, test.want, report, err)
			})
		})
	}
}

// A program that has said everything, but does not end, is killed when its time
// is over.
func TestProgramThatDoesNotEnd(t *testing.T) {
	hello := frame(wire.KindHello, wire.Hello{Version: wire.Version, InitialPages: 1}.Encode())
	end := frame(wire.KindEnd, wire.End{PeakPages: 1}.Encode())
	for name, frames := range map[string][][]byte{"without a word": nil, "after the hello": {hello}, "after the end": {hello, end}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runner := &nativeRunner{
					start: func(context.Context) (process, error) {
						return startPiped(func(in io.Reader, out io.Writer) int {
							says(0, frames...)(in, out)
							_, _ = io.Copy(io.Discard, in)
							return 3
						}), nil
					},
					free: func() error { return nil },
				}
				e := cleanUp(t, ready{runner: runner, backend: Native, pages: 1}.engine(nil))
				_, report, err := e.Probe(t.Context(), scriptSource(oneStream), ProbeOptions{})
				wantReason(t, ReasonWork, report, err)
				if report.Work != DefaultLimits().Work {
					t.Errorf("it took %v", report.Work)
				}
			})
		})
	}
}
