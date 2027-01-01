package mediabox

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/big"
	"math/bits"
	"slices"
	"strings"
	"testing"
)

func mp4Box(kind string, content ...[]byte) []byte {
	body := slices.Concat(content...)
	return slices.Concat(binary.BigEndian.AppendUint32(nil, uint32(boxHead+len(body))), []byte(kind), body)
}

func numbers(all ...uint32) []byte {
	var b []byte
	for _, n := range all {
		b = binary.BigEndian.AppendUint32(b, n)
	}
	return b
}

// These make a header with the tracks 1 and 3, and fragments of them.
func tkhd(track uint32) []byte { return mp4Box("tkhd", numbers(7, 0, 0, track)) }

// movieHeader3 has the track 1, another trak for 3, and this many mvex.
func movieHeader3(trak []byte, count int) []byte {
	trex := func(id uint32) []byte { return mp4Box("trex", numbers(0, id, 1, 0, 0, 0)) }
	var mvex []byte
	switch count {
	case 1:
		mvex = mp4Box("mvex", trex(1), trex(3))
	case 2:
		mvex = slices.Concat(mp4Box("mvex", trex(1)), mp4Box("mvex", trex(3)))
	}
	return slices.Concat(mp4Box("ftyp"), mp4Box("moov", mp4Box("trak", tkhd(1)), trak, mvex))
}

func movieHeader(tracks ...uint32) []byte {
	var traks, extends [][]byte
	for _, id := range tracks {
		traks = append(traks, mp4Box("trak", tkhd(id), mp4Box("mdia")))
		extends = append(extends, mp4Box("trex", numbers(0, id, 1, 0, 0, 0)))
	}
	return slices.Concat(
		mp4Box("ftyp", []byte("iso5")),
		mp4Box("moov", mp4Box("mvhd", make([]byte, 100)), slices.Concat(traks...), mp4Box("mvex", extends...)))
}

// tfhd says that each sample has 5 bytes.
func tfhd(track uint32) []byte {
	return mp4Box("tfhd", numbers(tfhdBaseIsMoof|tfhdDuration|tfhdSize, track, 40, 5))
}

func tfdt(time uint64) []byte {
	return mp4Box("tfdt", binary.BigEndian.AppendUint64(numbers(1<<24), time))
}

// trun has two samples without numbers of their own.
func trun(start uint32) []byte { return mp4Box("trun", numbers(trunDataOffset, 2, start)) }

func movieFragment(data int, trafs ...[]byte) []byte {
	return slices.Concat(mp4Box("moof", mp4Box("mfhd", numbers(0, 1)), slices.Concat(trafs...)), mp4Box("mdat", make([]byte, data)))
}

// fragmentSize is the size of the head of a fragment with one track, up to its data.
const fragmentSize = 8 + 16 + 8 + 24 + 20 + 20 + 8

func goodFragment(data int) []byte {
	return movieFragment(data, mp4Box("traf", tfhd(3), tfdt(9), trun(fragmentSize)))
}

// A part comes out as it came in, whatever the pieces are. A header does so at its end, and
// the head of a fragment when it is complete.
func TestBoxes(t *testing.T) {
	sizes := mp4Box("trun", numbers(trunDataOffset|trunFirstFlags|trunDurationField|trunSampleSize, 2, fragmentSize+20, 0, 40, 6, 40, 4))
	for name, test := range map[string]struct {
		part   []byte
		header bool
	}{
		"a header":         {movieHeader(1, 3), true},
		"no fragment":      {nil, false},
		"a fragment":       {goodFragment(10), false},
		"more data":        {goodFragment(100), false},
		"two fragments":    {slices.Concat(goodFragment(10), goodFragment(12)), false},
		"sizes of samples": {movieFragment(10, mp4Box("traf", tfhd(1), tfdt(math.MaxInt64), sizes)), false},
		"two tracks": {movieFragment(20,
			mp4Box("traf", tfhd(1), tfdt(0), trun(fragmentSize+72)),
			mp4Box("traf", tfhd(3), tfdt(0), trun(fragmentSize+72+10))), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, piece := range []int{1, 7, len(test.part) + 1} {
				b := boxes{header: test.header, tracks: []uint32{1, 3}}
				var got []byte
				for data := range slices.Chunk(test.part, piece) {
					if err := b.add(data); err != nil {
						t.Fatal(err)
					}
					if test.header && len(b.out) > 0 {
						t.Error("a header was returned before its end")
					}
					got = append(got, b.take()...)
					if head := len(got) % len(test.part); !test.header && head > 0 && head < fragmentSize {
						t.Errorf("%d bytes of a head were returned", head)
					}
				}
				if err := b.end(); err != nil {
					t.Fatal(err)
				}
				if got = append(got, b.take()...); !bytes.Equal(got, test.part) {
					t.Errorf("in pieces of %d: got %d bytes, want %d", piece, len(got), len(test.part))
				}
			}
		})
	}
}

func TestBoxesThatAreRefused(t *testing.T) {
	traf := func(content ...[]byte) []byte { return movieFragment(10, mp4Box("traf", content...)) }
	head := tfhd(3)
	mfhd := mp4Box("mfhd", numbers(0, 1))
	// change returns a good fragment with another number at this place.
	change := func(at int, n uint32) []byte {
		b := goodFragment(10)
		binary.BigEndian.PutUint32(b[at:], n)
		return b
	}
	for _, test := range []struct {
		name   string
		header bool
		want   error
		part   []byte
	}{
		{"an empty header", true, errBoxOrder, nil},
		{"a header without tracks", true, errBoxOrder, mp4Box("ftyp")},
		{"a moov in front", true, errBoxOrder, movieHeader(1, 3)[12:]},
		{"a fragment in a header", true, errBoxOrder, slices.Concat(movieHeader(1, 3), goodFragment(10))},
		{"HTML", true, errBox, []byte("<!DOCTYPE html><script>")},
		{"a track too much", true, errBoxTrack, movieHeader(1, 2, 3)},
		{"a track too few", true, errBoxTrack, movieHeader(1)},
		{"other tracks", true, errBoxTrack, movieHeader(1, 4)},
		{"a header cut off", true, errBox, movieHeader(1, 3)[:200]},
		{"a track without a tkhd", true, errBox, movieHeader3(mp4Box("trak", mp4Box("mdia")), 1)},
		{"a track with two tkhd", true, errBox, movieHeader3(mp4Box("trak", tkhd(3), tkhd(3)), 1)},
		{"two boxes for fragments", true, errBox, movieHeader3(mp4Box("trak", tkhd(3)), 2)},
		{"none of them", true, errBox, movieHeader3(mp4Box("trak", tkhd(3)), 0)},
		{"a box in a moov that is too long", true, errBox, slices.Concat(mp4Box("ftyp"), mp4Box("moov", numbers(100, 0)))},

		{"a header in a segment", false, errBoxOrder, movieHeader(1, 3)},
		{"data without a head", false, errBoxOrder, mp4Box("mdat", make([]byte, 5))},
		{"another box", false, errBoxOrder, mp4Box("free")},
		{"two heads", false, errBoxOrder, slices.Concat(goodFragment(0)[:fragmentSize-8], goodFragment(10))},
		{"a head without data", false, errBoxOrder, goodFragment(10)[:fragmentSize-8]},
		{"half a box", false, errBox, goodFragment(10)[:fragmentSize-4]},
		{"data cut off", false, errBox, goodFragment(10)[:fragmentSize+9]},
		{"a size of 0", false, errBox, numbers(0, 0)},
		{"a size of 64 bits", false, errBox, change(0, 1)},
		{"a head that is too large", false, errBox, change(0, maxHead+1)},

		{"no mfhd", false, errBox, slices.Concat(mp4Box("moof", mp4Box("traf", head, tfdt(0), trun(90))), mp4Box("mdat", make([]byte, 10)))},
		{"another box in a moof", false, errBox, slices.Concat(mp4Box("moof", mfhd, mp4Box("meta")), mp4Box("mdat"))},
		{"no track", false, errBox, movieFragment(10)},
		{"an unknown track", false, errBoxTrack, traf(tfhd(2), tfdt(0), trun(fragmentSize))},
		{"a track twice", false, errBoxTrack, movieFragment(20, mp4Box("traf", head, tfdt(0), trun(156)), mp4Box("traf", head, tfdt(0), trun(156)))},
		{"no samples", false, errBox, traf(head, tfdt(0))},
		{"no time", false, errBox, traf(head, trun(fragmentSize))},
		{"a time below 0", false, errBox, traf(head, tfdt(1<<63), trun(fragmentSize))},
		{"a time with 32 bits", false, errBox, traf(head, mp4Box("tfdt", numbers(0, 9)), trun(fragmentSize))},
		{"no tfhd", false, errBox, traf(tfdt(0), trun(fragmentSize))},
		{"places from elsewhere", false, errBox, traf(mp4Box("tfhd", numbers(tfhdSize, 3, 5)), tfdt(0), trun(fragmentSize))},
		{"an explicit base", false, errBox, traf(mp4Box("tfhd", numbers(tfhdBaseIsMoof|1, 3, 0, 0)), tfdt(0), trun(fragmentSize))},
		{"a tfhd that is too short", false, errBox, traf(mp4Box("tfhd", numbers(tfhdBaseIsMoof|tfhdSize, 3)), tfdt(0), trun(fragmentSize))},
		{"another box in a traf", false, errBox, traf(head, tfdt(0), mp4Box("senc", numbers(0, 0)))},

		{"samples before the data", false, errBoxData, traf(head, tfdt(0), trun(fragmentSize-1))},
		{"samples behind the data", false, errBoxData, traf(head, tfdt(0), trun(fragmentSize+1))},
		{"samples at a negative place", false, errBoxData, traf(head, tfdt(0), trun(math.MaxUint32))},
		{"no place", false, errBox, traf(head, tfdt(0), mp4Box("trun", numbers(0, 2, 0)))},
		{"no sample", false, errBox, traf(head, tfdt(0), mp4Box("trun", numbers(trunDataOffset, 0, fragmentSize)))},
		{"four billion samples", false, errBoxData, traf(head, tfdt(0), mp4Box("trun", numbers(trunDataOffset, math.MaxUint32, fragmentSize)))},
		// The product of both is negative in 64 bits.
		{"more bytes than a number can have", false, errBoxData, traf(
			mp4Box("tfhd", numbers(tfhdBaseIsMoof|tfhdSize, 3, 1<<31+1)), tfdt(0),
			mp4Box("trun", numbers(trunDataOffset, math.MaxUint32, fragmentSize+20)),
			mp4Box("trun", numbers(trunDataOffset|trunSampleSize, 1, fragmentSize+20, 5)))},
		{"samples without a size", false, errBox, traf(mp4Box("tfhd", numbers(tfhdBaseIsMoof, 3)), tfdt(0), trun(fragmentSize-8))},
		{"fewer sizes than samples", false, errBox, traf(head, tfdt(0), mp4Box("trun", numbers(trunDataOffset|trunSampleSize, 2, 88, 5)))},
		{"an unknown flag", false, errBox, traf(head, tfdt(0), mp4Box("trun", numbers(trunDataOffset|0x10, 2, fragmentSize)))},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := boxes{header: test.header, tracks: []uint32{1, 3}}
			err := b.add(test.part)
			if err == nil {
				err = b.end()
			}
			if err != test.want {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
}

// FuzzBoxes gives any bytes in pieces. What comes out is always the start of what went in,
// and never more than whole heads and their data.
func FuzzBoxes(f *testing.F) {
	f.Add(movieHeader(1, 3), true, uint8(5))
	f.Add(slices.Concat(goodFragment(10), goodFragment(30)), false, uint8(40))
	f.Add(movieFragment(10, mp4Box("traf", mp4Box("tfhd", numbers(tfhdBaseIsMoof|tfhdSize, 3, 1<<31+1)), tfdt(0),
		mp4Box("trun", numbers(trunDataOffset, math.MaxUint32, fragmentSize+20)),
		mp4Box("trun", numbers(trunDataOffset|trunSampleSize, 1, fragmentSize+20, 5)))), false, uint8(9))
	f.Add([]byte(strings.Repeat("\x00", 20)), false, uint8(1))
	f.Fuzz(func(t *testing.T, part []byte, header bool, piece uint8) {
		b := boxes{header: header, tracks: []uint32{1, 3}}
		var got []byte
		var err error
		for data := range slices.Chunk(part, int(piece)+1) {
			if err = b.add(data); err != nil {
				break
			}
			got = append(got, b.take()...)
			if header && len(got) > 0 {
				t.Fatal("a header was returned before its end")
			}
		}
		if err == nil && b.end() == nil {
			if got = append(got, b.take()...); !bytes.Equal(got, part) {
				t.Errorf("got %x of %x", got, part)
			}
		}
		if !bytes.HasPrefix(part, got) || len(got) > 0 && !header && string(got[4:8]) != "moof" {
			t.Errorf("got %x of %x", got, part)
		}
		if !header {
			checkSamples(t, got)
		}
	})
}

// checkSamples says if a sample in these fragments is outside of its data. It reads the
// boxes again, with numbers that cannot overflow.
func checkSamples(t *testing.T, part []byte) {
	u32 := binary.BigEndian.Uint32
	// each visits the boxes of a kind, which the check found to be complete.
	each := func(in []byte, kind string, visit func([]byte)) {
		for len(in) > 0 {
			if string(in[4:8]) == kind {
				visit(in[8:u32(in)])
			}
			in = in[u32(in):]
		}
	}
	for len(part) > 0 {
		moof := part[:u32(part)]
		data := part[len(moof):]
		low, high := big.NewInt(int64(len(moof)+8)), big.NewInt(int64(len(moof))+int64(u32(data)))
		each(moof[8:], "traf", func(traf []byte) {
			var size uint32
			each(traf, "tfhd", func(b []byte) {
				if at := 8 + 4*bits.OnesCount32(u32(b)&0xa); u32(b)&tfhdSize != 0 {
					size = u32(b[at:])
				}
			})
			each(traf, "trun", func(b []byte) {
				start := big.NewInt(int64(int32(u32(b[8:]))))
				end := new(big.Int).Mul(big.NewInt(int64(u32(b[4:]))), big.NewInt(int64(size)))
				if fields := bits.OnesCount32(u32(b) & 0xf00); u32(b)&trunSampleSize != 0 {
					end.SetInt64(0)
					at := 12 + int(u32(b)&trunFirstFlags) + int(u32(b)&trunDurationField)/64
					for ; at < len(b); at += 4 * fields {
						end.Add(end, big.NewInt(int64(u32(b[at:]))))
					}
				}
				if end.Add(end, start); start.Cmp(low) < 0 || end.Cmp(high) > 0 {
					t.Errorf("samples from %v to %v are not in the data from %v to %v", start, end, low, high)
				}
			})
		})
		part = data[min(int(u32(data)), len(data)):]
	}
}
