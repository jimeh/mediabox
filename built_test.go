package mediabox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/experimental"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/testbed"
	"github.com/jimeh/mediabox/internal/wire"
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

// element returns an element of Matroska. Its size always takes 8 bytes.
func element(id string, content ...[]byte) []byte {
	data := bytes.Join(content, nil)
	return append(binary.BigEndian.AppendUint64([]byte(id), 1<<56|uint64(len(data))), data...)
}

const (
	kindOfVideo    = 1
	kindOfSound    = 2
	kindOfSubtitle = 17
)

// matroskaTrack is a track without a CodecPrivate if that is nil.
type matroskaTrack struct {
	kind    byte
	codec   string
	private []byte
}

// matroska returns a file with these tracks and one packet of the first one.
func matroska(tracks []matroskaTrack, packet []byte) []byte {
	var entries [][]byte
	for i, track := range tracks {
		number := binary.BigEndian.AppendUint16(nil, uint16(i+1))
		parts := [][]byte{
			element("\xd7", number), element("\x73\xc5", number), element("\x83", []byte{track.kind}),
			element("\x86", []byte(track.codec)), element("\x53\x6e", []byte("a name")),
		}
		if track.private != nil {
			parts = append(parts, element("\x63\xa2", track.private))
		}
		if track.kind == kindOfVideo {
			parts = append(parts, element("\xe0", element("\xb0", []byte{128}), element("\xba", []byte{96})))
		}
		entries = append(entries, element("\xae", parts...))
	}
	return slices.Concat(
		element("\x1a\x45\xdf\xa3", element("\x42\x82", []byte("matroska"))),
		element("\x18\x53\x80\x67",
			element("\x15\x49\xa9\x66", element("\x2a\xd7\xb1", []byte{0x0f, 0x42, 0x40})), // 1 ms
			element("\x16\x54\xae\x6b", entries...),
			element("\x1f\x43\xb6\x75", element("\xe7", []byte{0}),
				element("\xa3", []byte("\x81\x00\x00\x80"), packet))), // track 1, time 0, a key frame
	)
}

// h264Picture returns a grey picture of 128x96 in H.264, with the parameter sets in
// front of it. Its samples are not compressed.
func h264Picture() []byte {
	b := []byte("\x00\x00\x00\x01\x67\x42\x00\x0a\xf8\x41\xa2" + "\x00\x00\x00\x01\x68\xce\x38\x80" +
		"\x00\x00\x00\x01\x65\x88\x84\x21\xa0")
	for i := range 128 * 96 / 256 {
		if i > 0 {
			b = append(b, 0x0d, 0x00)
		}
		b = append(b, bytes.Repeat([]byte{0x80}, 384)...)
	}
	return append(b, 0x80)
}

// flash returns an FLV file with a little silence. FFmpeg only knows its stream when
// it has read the first packet.
func flash() []byte {
	b := []byte("FLV\x01\x04\x00\x00\x00\x09\x00\x00\x00\x00")
	for i := range byte(10) {
		// A tag of sound with 1025 bytes at 10 ms each. 0x3f is PCM with 44.1 kHz, 16
		// bits and two channels.
		b = append(b, 8, 0, 4, 1, 0, 0, 10*i, 0, 0, 0, 0, 0x3f)
		b = append(b, make([]byte, 1024)...)
		b = append(b, 0, 0, 4, 12) // the size of the tag
	}
	return b
}

// waveWithMask returns a WAV file with one sample of silence, which says with bits which
// channels it has.
func waveWithMask(channels uint16, mask uint32) []byte {
	const rate = 48000
	frame := 2 * channels
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), 60+uint32(frame))
	b = append(b, "WAVEfmt \x28\x00\x00\x00\xfe\xff"...)
	b = binary.LittleEndian.AppendUint16(b, channels)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*uint32(frame))
	b = binary.LittleEndian.AppendUint16(b, frame)
	b = append(b, "\x10\x00\x16\x00\x10\x00"...)
	b = binary.LittleEndian.AppendUint32(b, mask)
	b = append(b, "\x01\x00\x00\x00\x00\x00\x10\x00\x80\x00\x00\xaa\x00\x38\x9b\x71data"...) // PCM
	b = binary.LittleEndian.AppendUint32(b, uint32(frame))
	return append(b, make([]byte, frame)...)
}

// flashWithChannels returns an FLV file with sound that names each of its channels by
// a number. Those that are not known are 0xff.
func flashWithChannels(numbers ...byte) []byte {
	b := []byte("FLV\x01\x04\x00\x00\x00\x09\x00\x00\x00\x00")
	for _, body := range [][]byte{
		append([]byte{0x94, 'f', 'L', 'a', 'C', 2, byte(len(numbers))}, numbers...),
		append([]byte("\x91fLaC"), make([]byte, 64)...),
	} {
		b = append(b, 8, 0, 0, byte(len(body)), 0, 0, 0, 0, 0, 0, 0)
		b = append(b, body...)
		b = binary.BigEndian.AppendUint32(b, uint32(11+len(body)))
	}
	return b
}

// ambisonic returns a Matroska file with ambisonic sound in Opus.
func ambisonic(channels byte) []byte {
	head := slices.Concat([]byte("OpusHead\x01"), []byte{channels}, []byte("\x00\x00\x80\xbb\x00\x00\x00\x00\x02"),
		[]byte{channels, 0})
	for i := range channels {
		head = append(head, i)
	}
	return matroska([]matroskaTrack{{kindOfSound, "A_OPUS", head}}, []byte{0xfc})
}

// testLayouts reads files that say in different ways which channels they have.
func testLayouts(t *testing.T, e *Engine) {
	for _, test := range []struct {
		name     string
		file     []byte
		channels int
		want     string
	}{
		{"only the number of channels", wave(), 2, ""},
		{"a name", waveWithMask(6, 0x60f), 6, "5.1(side)"},
		{"channels that have no name together", waveWithMask(4, 0x10b), 4, "4 channels (FL+FR+LFE+BC)"},
		{"ambisonic", ambisonic(4), 4, "ambisonic 1"},
		{"ambisonic with two others", ambisonic(6), 6, "ambisonic 1+stereo"},
		{"an order of its own", flashWithChannels(1, 0), 2, "2 channels (FR+FL)"},
		{"one channel that is not known", flashWithChannels(0, 0xff), 2, "2 channels (FL+UNK)"},
		{"no channel that is known", flashWithChannels(0xff, 0xff), 2, ""},
		{"a list that is too long", flashWithChannels(make([]byte, 40)...), 40, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe, report, err := e.Probe(t.Context(), FromReaderAt(bytes.NewReader(test.file), int64(len(test.file))), ProbeOptions{})
			wantReason(t, "", report, err)
			if len(probe.Facts.Streams) != 1 || probe.Facts.Streams[0].Audio == nil {
				t.Fatalf("got %+v", probe.Facts)
			}
			if sound := probe.Facts.Streams[0].Audio; sound.Channels != test.channels || sound.Layout != test.want {
				t.Errorf("got %+v", sound)
			}
		})
	}
}

// testManyStreams reads files with as many streams as are described, and with more.
func testManyStreams(t *testing.T, e *Engine) {
	const tooMany = "The file has too many streams, so some are left out"
	for _, count := range []int{wire.MaxStreams, wire.MaxStreams + 1, 300, wire.MaxStreamsFound + 1} {
		tracks := slices.Repeat([]matroskaTrack{{kindOfSubtitle, "S_TEXT/UTF8", nil}}, count)
		file := matroska(tracks, []byte("a line"))
		probe, report, err := e.Probe(t.Context(), FromReaderAt(bytes.NewReader(file), int64(len(file))),
			ProbeOptions{Tags: true, CodecHeaders: true})
		wantReason(t, "", report, err)
		left := min(count, wire.MaxStreamsFound) - wire.MaxStreams
		if len(probe.Facts.Streams) != wire.MaxStreams || probe.Facts.StreamsLeftOut != left {
			t.Errorf("got %d streams of %d, and %d left out", len(probe.Facts.Streams), count, probe.Facts.StreamsLeftOut)
		}
		warned := slices.ContainsFunc(report.Warnings, func(w Warning) bool { return w.Template == tooMany })
		if warned != (left > 0) {
			t.Errorf("the warnings for %d streams are %+v", count, report.Warnings)
		}
	}
}

// testCodecHeaders reads the headers of a Matroska file with the real module.
func testCodecHeaders(t *testing.T, e *Engine) {
	const most = wire.MaxCodecHeader
	random := rand.NewChaCha8([32]byte{})
	private := func(size int) []byte {
		b := make([]byte, size)
		_, _ = random.Read(b) // never fails
		return b
	}
	text := []byte("[Script Info]\x00\xff\xfe\r\n")
	// Blocks of 4096 samples, 44.1 kHz, two channels and 16 bits.
	streamInfo := append([]byte("\x10\x00\x10\x00\x00\x00\x00\x00\x00\x00\x0a\xc4\x42\xf0"), make([]byte, 20)...)
	tracks := []matroskaTrack{
		{kindOfVideo, "V_MPEG4/ISO/AVC", nil}, // has it only in its packet
		{kindOfSubtitle, "S_TEXT/ASS", text},
		{kindOfSubtitle, "S_TEXT/UTF8", nil},
		{kindOfSubtitle, "S_TEXT/ASS", private(most + 1)},
		// FFmpeg drops the one of VP9, and all of FLAC but the STREAMINFO.
		{kindOfVideo, "V_VP9", []byte("\x01\x01\x00\x02\x01\x0a\x03\x01\x08")},
		{kindOfSound, "A_FLAC", slices.Concat([]byte("fLaC\x80\x00\x00\x22"), streamInfo)},
	}
	want := []CodecHeader{{}, {len(text), text}, {}, {Size: most + 1}, {}, {len(streamInfo), streamInfo}}
	keep := func(size int) {
		data := private(size)
		tracks = append(tracks, matroskaTrack{kindOfSubtitle, "S_TEXT/ASS", data})
		want = append(want, CodecHeader{size, data})
	}
	leaveOut := func(size int) {
		tracks = append(tracks, matroskaTrack{kindOfSubtitle, "S_TEXT/ASS", private(size)})
		want = append(want, CodecHeader{Size: size})
	}
	for range wire.MaxCodecHeaders/most - 1 {
		keep(most)
	}
	leaveOut(most)
	keep(most - len(text) - len(streamInfo)) // and now nothing is left
	leaveOut(1)

	data := matroska(tracks, h264Picture())
	probe := func(asked bool) (*Probe, Report) {
		source := FromReaderAt(bytes.NewReader(data), int64(len(data)))
		probe, report, err := e.Probe(t.Context(), source, ProbeOptions{Tags: true, CodecHeaders: asked})
		wantReason(t, "", report, err)
		report.OutputBytes, report.PeakMemory = 0, 0
		report.Total, report.Work, report.Storage = 0, 0, 0
		return probe, report
	}
	plain, plainReport := probe(false)
	found, report := probe(true)
	if plain.CodecHeaders != nil {
		t.Errorf("got %s without being asked", sizes(plain.CodecHeaders))
	}
	// FFmpeg has found the parameter sets in the packet, but only later.
	if video := found.Facts.Streams[0].Video; video == nil || video.PixelFormat != "yuv420p" || !video.KeyFrame {
		t.Errorf("the picture was not read: %+v", video)
	}
	if !reflect.DeepEqual(found.CodecHeaders, want) {
		t.Errorf("got\n%s, want\n%s", sizes(found.CodecHeaders), sizes(want))
	}
	if !reflect.DeepEqual(found.Facts, plain.Facts) || !reflect.DeepEqual(found.Tags, plain.Tags) {
		t.Errorf("the facts or tags are others:\n%+v\n%+v", found.Facts, plain.Facts)
	}
	if !reflect.DeepEqual(report, plainReport) {
		t.Errorf("the reports differ:\n%+v\n%+v", report, plainReport)
	}

	late, report, err := e.Probe(t.Context(), FromReaderAt(bytes.NewReader(flash()), int64(len(flash()))),
		ProbeOptions{CodecHeaders: true})
	wantReason(t, "", report, err)
	if len(late.Facts.Streams) != 1 || !reflect.DeepEqual(late.CodecHeaders, []CodecHeader{{}}) {
		t.Errorf("got %s for %+v", sizes(late.CodecHeaders), late.Facts)
	}
}

// builtModule returns the real module.
func builtModule(t testing.TB) builtFile {
	t.Helper()
	module := embedded.Module(testbed.BuiltFiles(t))
	if err := module.Check(); err != nil {
		t.Fatal(err)
	}
	return module
}

// The built files work with both runners and give the same.
func TestBuiltFiles(t *testing.T) {
	t.Parallel()
	files := testbed.BuiltFiles(t)
	// Compiling the whole module is slow with the race detector.
	ctx := experimental.WithCompilationWorkers(t.Context(), runtime.GOMAXPROCS(0))
	native, err := New(ctx, Config{Files: files, Backend: Native})
	if errors.Is(err, embedded.ErrMissing) {
		testbed.Unbuilt(t, "the native program")
	}
	if err != nil {
		t.Fatal(err, errors.Unwrap(err))
	}
	cleanUp(t, native)
	inside, err := New(ctx, Config{Files: files, Backend: Wazero})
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

	for _, e := range []*Engine{native, inside} {
		t.Run("codec headers/"+e.Backend().String(), func(t *testing.T) { testCodecHeaders(t, e) })
		t.Run("layouts/"+e.Backend().String(), func(t *testing.T) { testLayouts(t, e) })
		t.Run("many streams/"+e.Backend().String(), func(t *testing.T) { testManyStreams(t, e) })
	}
}
