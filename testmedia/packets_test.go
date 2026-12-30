package testmedia

import (
	"cmp"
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
	files := media(t, "files")
	at := slices.IndexFunc(files, func(m medium) bool { return m.name == "zlib-tracks.mkv" })
	if at < 0 {
		t.Skip("the file is missing")
	}
	list, _ := packets(t, files[at], mediabox.Native)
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
