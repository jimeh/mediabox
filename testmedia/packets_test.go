package testmedia

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jimeh/mediabox"
)

// Both runners list the same packets, and those are the packets of ffprobe.
func TestPackets(t *testing.T) {
	var small []medium
	for _, m := range media(t, "small", "files", "long", "public") {
		if m.size < 20<<20 {
			small = append(small, m)
		}
	}
	each(t, small, func(t *testing.T, m medium) {
		found, report := packets(t, m, mediabox.Native)
		again, reportAgain := packets(t, m, mediabox.Wazero)
		if !reflect.DeepEqual(found, again) {
			t.Error("the runners list different packets")
		}
		if a, b := comparable(report), comparable(reportAgain); !reflect.DeepEqual(a, b) {
			t.Errorf("the reports differ:\nnative %+v\nwazero %+v", a, b)
		}
		all := ask(t, m, "-show_entries", "packet=stream_index,pts,dts,duration,size,pos,flags:stream=time_base").Packets
		if len(all) != len(found.Packets) {
			t.Errorf("there are %d packets, and ffprobe lists %d", len(found.Packets), len(all))
		}
		if m.name == "fragments-sound-goes-on.mp4" {
			// ffprobe reads the index at the end, and goes from track to track by
			// time. The module does not use it, and goes through the file.
			slices.SortStableFunc(all, func(a, b probedPacket) int { return cmp.Compare(a.at(t), b.at(t)) })
			slices.SortStableFunc(found.Packets, func(a, b mediabox.Packet) int { return cmp.Compare(a.Position, b.Position) })
		}
		wrong := 0
		for i := range min(len(all), len(found.Packets)) {
			us, them := packetText(found.Packets[i]), all[i].text(t)
			if us == them {
				continue
			}
			if wrong++; wrong <= 5 {
				t.Errorf("packet %d is\n%s, and ffprobe says\n%s", i, us, them)
			}
		}
		if wrong > 0 {
			t.Errorf("%d of %d packets are different", wrong, len(all))
		}
	})
}

// The sizes of packets that are compressed in the container are those after
// unpacking.
func TestUnpackedSizes(t *testing.T) {
	list, _ := packets(t, find(t, "files", "zlib-tracks.mkv"), mediabox.Native)
	sound, texts := 0, 0
	for _, p := range list.Packets {
		switch p.Stream {
		case 1:
			if sound++; p.Size != 768 { // 192 kbit/s of AC-3
				t.Errorf("a packet of the sound has %d bytes", p.Size)
			}
		case 2:
			if texts++; p.Size != int64(len("Line 0")) && p.Size != int64(len("Line 10")) {
				t.Errorf("a subtitle has %d bytes", p.Size)
			}
		}
	}
	if sound == 0 || texts == 0 {
		t.Errorf("there are %d packets of sound and %d subtitles", sound, texts)
	}
}

func packetText(p mediabox.Packet) string {
	flags := []byte("___")
	for i, flag := range []mediabox.PacketFlags{mediabox.PacketKey, mediabox.PacketDiscard, mediabox.PacketCorrupt} {
		if p.Flags&flag != 0 {
			flags[i] = "KDC"[i]
		}
	}
	return fmt.Sprintf("stream %d pts %s dts %s duration %s size %d at %d %s",
		p.Stream, ticks(p.PTS), ticks(p.DTS), ticks(p.Duration), p.Size, p.Position, flags)
}

func ticks(n int64) string {
	if n == mediabox.UnknownTicks {
		return "?"
	}
	return strconv.FormatInt(n, 10)
}

func (p probedPacket) text(t testing.TB) string {
	t.Helper()
	size, err := strconv.ParseInt(p.Size, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	q := mediabox.Packet{
		Stream: p.Stream, PTS: mediabox.UnknownTicks, DTS: mediabox.UnknownTicks,
		Duration: mediabox.UnknownTicks, Size: size, Position: p.at(t),
	}
	for to, from := range map[*int64]*int64{&q.PTS: p.PTS, &q.DTS: p.DTS, &q.Duration: p.Duration} {
		if from != nil {
			*to = *from
		}
	}
	for letter, flag := range map[string]mediabox.PacketFlags{
		"K": mediabox.PacketKey, "D": mediabox.PacketDiscard, "C": mediabox.PacketCorrupt,
	} {
		if strings.Contains(p.Flags, letter) {
			q.Flags |= flag
		}
	}
	return packetText(q)
}

// at returns the position in the file, or -1 if it is not known.
func (p probedPacket) at(t testing.TB) int64 {
	t.Helper()
	if p.Position == "" {
		return -1
	}
	position, err := strconv.ParseInt(p.Position, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return position
}

// wave returns a WAV file with this many seconds of silence.
func wave(seconds int) []byte {
	const rate, frame = 48000, 4
	size := uint32(seconds * rate * frame)
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), 36+size)
	b = append(b, "WAVEfmt \x10\x00\x00\x00\x01\x00\x02\x00"...)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*frame)
	b = append(b, "\x04\x00\x10\x00data"...)
	b = binary.LittleEndian.AppendUint32(b, size)
	return append(b, make([]byte, size)...)
}

// deadline is a context whose time is over when its channel is closed.
type deadline struct {
	context.Context
	over chan struct{}
}

func (d deadline) Done() <-chan struct{} { return d.over }

func (d deadline) Err() error {
	select {
	case <-d.over:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// A run that ends before the end of the file returns the packets that it has
// read. Each case ends after FFmpeg has recognized the stream, because it returns
// no packet before.
func TestPacketsOfPart(t *testing.T) {
	file := wave(60)
	e := engine(t, mediabox.Native)
	all, _, err := e.Packets(t.Context(), mediabox.FromReaderAt(bytes.NewReader(file), int64(len(file))), mediabox.PacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		limits mediabox.Limits
		block  bool // the last request
		want   mediabox.Reason
		// missing is how many packets may be missing.
		missing int
	}{
		"bytes":    {mediabox.Limits{ReadBytes: 4 << 20}, false, mediabox.ReasonBytes, 0},
		"requests": {mediabox.Limits{Requests: 20}, false, mediabox.ReasonRequests, 0},
		"time":     {mediabox.Limits{}, true, mediabox.ReasonTime, 0},
		"output":   {mediabox.Limits{Output: 20_000}, false, mediabox.ReasonOutput, 128},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := deadline{Context: t.Context(), over: make(chan struct{})}
			requests, end := 0, int64(0)
			source := mediabox.Source{Size: int64(len(file)), ReadAt: func(ctx2 context.Context, b []byte, offset int64) (int, error) {
				if requests++; test.block && requests == 20 {
					close(ctx.over)
					<-ctx2.Done()
					return 0, ctx2.Err()
				}
				end = max(end, offset+int64(len(b)))
				return bytes.NewReader(file).ReadAt(b, offset)
			}}
			list, report, err := e.Packets(ctx, source, mediabox.PacketOptions{Limits: test.limits})
			if report.Reason != test.want || list == nil {
				t.Fatalf("%v, %+v", err, report)
			}
			got := len(list.Packets)
			if !slices.Equal(list.Packets, all.Packets[:got]) {
				t.Fatal("the packets are not the first ones of the file")
			}
			want := 0 // that were read as a whole
			for _, p := range all.Packets {
				if p.Position+p.Size <= end {
					want++
				}
			}
			t.Logf("%d of %d packets that were read, and %d in all", got, want, len(all.Packets))
			if got == 0 || got < want-test.missing {
				t.Errorf("there are %d of %d packets", got, want)
			}
		})
	}
}
