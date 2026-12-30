package mediabox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/experimental"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
)

// wave returns one second of silence as a WAV file.
func wave() []byte {
	const rate, frame = 48000, 4
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), 36+rate*frame)
	b = append(b, "WAVEfmt \x10\x00\x00\x00\x01\x00\x02\x00"...)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*frame)
	b = append(b, "\x04\x00\x10\x00data"...)
	b = binary.LittleEndian.AppendUint32(b, rate*frame)
	return append(b, make([]byte, rate*frame)...)
}

// builtModule returns the embedded module.
func builtModule(t testing.TB) builtFile {
	t.Helper()
	module := embedded.Module()
	if err := module.Check(); errors.Is(err, embedded.ErrMissing) {
		testbed.Unbuilt(t, "the module")
	} else if err != nil {
		t.Fatal(err)
	}
	return module
}

// The embedded files work with both runners and give the same.
func TestBuiltFiles(t *testing.T) {
	t.Parallel()
	// Compiling the whole module is slow with the race detector.
	ctx := experimental.WithCompilationWorkers(t.Context(), runtime.GOMAXPROCS(0))
	native, err := New(ctx, Config{Backend: Native})
	if errors.Is(err, embedded.ErrMissing) {
		testbed.Unbuilt(t, "the native program")
	}
	if err != nil {
		t.Fatal(err, errors.Unwrap(err))
	}
	cleanUp(t, native)
	inside, err := New(ctx, Config{Backend: Wazero})
	if err != nil {
		t.Fatal(err, errors.Unwrap(err))
	}
	cleanUp(t, inside)
	if native.Version() != inside.Version() {
		t.Errorf("the versions are %+v and %+v", native.Version(), inside.Version())
	}

	source := func(b []byte) Source { return FromReaderAt(bytes.NewReader(b), int64(len(b))) }
	var probes []*Probe
	var lists []*Packets
	for _, e := range []*Engine{native, inside} {
		probe, report, err := e.Probe(t.Context(), source(wave()), ProbeOptions{Tags: true})
		wantReason(t, "", report, err)
		if len(probe.Facts.Streams) != 1 || probe.Facts.Streams[0].Audio == nil {
			t.Fatalf("got %+v", probe.Facts)
		}
		stream := probe.Facts.Streams[0]
		if probe.Facts.Format != "wav" || stream.Codec != "pcm_s16le" ||
			stream.Audio.SampleRate != 48000 || stream.Audio.Channels != 2 ||
			probe.Facts.Duration == nil || *probe.Facts.Duration != time.Second {
			t.Errorf("got %+v", probe.Facts)
		}
		packets, report, err := e.Packets(t.Context(), source(wave()), PacketOptions{})
		wantReason(t, "", report, err)
		var size int64
		for _, p := range packets.Packets {
			size += p.Size
		}
		if size != 48000*4 {
			t.Errorf("the packets have %d bytes", size)
		}
		_, report, err = e.Probe(t.Context(), source(bytes.Repeat([]byte("no media "), 1000)), ProbeOptions{})
		wantReason(t, ReasonInvalid, report, err)
		probes, lists = append(probes, probe), append(lists, packets)
	}
	if !reflect.DeepEqual(probes[0], probes[1]) || !reflect.DeepEqual(lists[0], lists[1]) {
		t.Errorf("the results differ:\n%+v\n%+v", probes[0], probes[1])
	}
}
