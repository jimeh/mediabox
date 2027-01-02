package mediabox

import (
	"bytes"
	"encoding/binary"
	"math"
	"reflect"
	"slices"
	"testing"
)

// describedTrack is a trak with these sample entries.
func describedTrack(id uint32, entries ...[]byte) []byte {
	stsd := mp4Box("stsd", numbers(0, uint32(len(entries))), slices.Concat(entries...))
	return mp4Box("trak", tkhd(id), mp4Box("mdia", mp4Box("minf", mp4Box("stbl", stsd))))
}

// describedHeader is a header with these traks.
func describedHeader(traks ...[]byte) []byte {
	var extends []byte
	for _, trak := range traks {
		id, _ := trackID(trak[boxHead:])
		extends = append(extends, mp4Box("trex", numbers(0, id, 1, 0, 0, 0))...)
	}
	return slices.Concat(mp4Box("ftyp", []byte("iso5")), mp4Box("moov", slices.Concat(traks...), mp4Box("mvex", extends)))
}

func pictureEntry(kind string, boxes ...[]byte) []byte {
	return mp4Box(kind, make([]byte, pictureFields), slices.Concat(boxes...))
}

func soundEntry(kind string, boxes ...[]byte) []byte {
	return mp4Box(kind, make([]byte, soundFields), slices.Concat(boxes...))
}

// with returns a copy of data with other bytes at this place.
func with(data []byte, at int, other ...byte) []byte {
	data = bytes.Clone(data)
	copy(data[at:], other)
	return data
}

var (
	avcC  = []byte{1, 0x64, 0, 0x1f, 0xff, 0xe0, 0}
	hvcC  = with(make([]byte, 23), 0, 1, 2, 0x20, 0, 0, 0, 0x90, 0, 0, 0, 0, 0, 150)
	av1C  = []byte{0x81, 8, 0x4e, 0} // 10 bits, 4:2:0 and the position 2
	hdr10 = []byte("nclx\x00\x09\x00\x10\x00\x09\x00")
	vpcC  = []byte{1, 0, 0, 0, 2, 51, 10<<4 | 2, 9, 16, 9, 0, 0}

	dolbyFilm = pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 6, 1))
	aacSound  = soundEntry("mp4a", esds(0x40, 0x11, 0x90))
)

func dolbyBox(kind string, profile, level, compatible byte) []byte {
	return mp4Box(kind, with(make([]byte, 24), 0, 1, 0, profile<<1|level>>5, level<<3|5, compatible<<4))
}

// tagged is a descriptor, whose size has as many bytes as the muxer writes.
func tagged(tag byte, content ...byte) []byte {
	return append([]byte{tag, 0x80, 0x80, 0x80, byte(len(content))}, content...)
}

func esds(object byte, description ...byte) []byte {
	config := append([]byte{object, 0x15}, make([]byte, 11)...)
	if len(description) > 0 {
		config = append(config, tagged(5, description...)...)
	}
	return esdsOf(append([]byte{0, 2, 0}, tagged(4, config...)...))
}

func esdsOf(stream []byte) []byte { return mp4Box("esds", make([]byte, 4), tagged(3, stream...)) }

// namedCodecs has a sample entry for each form of a name, and for each reason to have none.
var namedCodecs = []struct {
	name                string
	sound               bool
	entry               []byte
	codec, supplemental string
}{
	{"H.264", false, pictureEntry("avc1", mp4Box("avcC", avcC)), "avc1.64001f", ""},
	{"H.264 behind another box", false, pictureEntry("avc1", mp4Box("pasp"), mp4Box("avcC", with(avcC, 1, 0x42, 0xe0, 0x0b))), "avc1.42e00b", ""},
	{"the first of two avcC", false, pictureEntry("avc1", mp4Box("avcC", avcC), mp4Box("avcC", with(avcC, 1, 1, 2, 3))), "avc1.64001f", ""},
	{"an empty avcC in front of another", false, pictureEntry("avc1", mp4Box("avcC"), mp4Box("avcC", avcC)), "", ""},
	{"a short avcC", false, pictureEntry("avc1", mp4Box("avcC", avcC[:6])), "", ""},
	{"avcC of another version", false, pictureEntry("avc1", mp4Box("avcC", with(avcC, 0, 2))), "", ""},
	{"H.264 without a level", false, pictureEntry("avc1", mp4Box("avcC", with(avcC, 3, 0))), "", ""},
	{"H.264 without avcC", false, pictureEntry("avc1"), "", ""},
	{"avc3", false, pictureEntry("avc3", mp4Box("avcC", avcC)), "", ""},

	{"HEVC", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC)), "hvc1.2.4.L150.90", ""},
	{
		"HEVC with every field", false,
		pictureEntry("hvc1", mp4Box("hvcC", with(hvcC, 1, 0xff, 0xff, 0xff, 0xff, 0xfe, 1, 0, 2, 0, 0, 0xff, 255))),
		"hvc1.C31.7FFFFFFF.H255.1.0.2.0.0.FF", "",
	},
	{"HEVC without constraints", false, pictureEntry("hvc1", mp4Box("hvcC", with(hvcC, 1, 0x41, 0x60, 0, 0, 0, 0))), "hvc1.A1.6.L150", ""},
	{"HEVC without a profile", false, pictureEntry("hvc1", mp4Box("hvcC", with(hvcC, 1, 0xe0))), "", ""},
	{"HEVC without a level", false, pictureEntry("hvc1", mp4Box("hvcC", with(hvcC, 12, 0))), "", ""},
	{"a short hvcC", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC[:22])), "", ""},
	{"an empty hvcC with Dolby Vision", false, pictureEntry("hvc1", mp4Box("hvcC"), dolbyBox("dvvC", 8, 6, 1)), "", ""},

	{"Dolby Vision like HDR10", false, dolbyFilm, "hvc1.2.4.L150.90", "dvh1.08.06/db1p"},
	{"Dolby Vision like SDR", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvcC", 8, 1, 2)), "hvc1.2.4.L150.90", "dvh1.08.01/db2g"},
	{"Dolby Vision like HLG", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 13, 4)), "hvc1.2.4.L150.90", "dvh1.08.13/db4h"},
	{"Dolby Vision like Blu-ray", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 6, 6)), "hvc1.2.4.L150.90", ""},
	{"Dolby Vision of level 0", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 0, 1)), "hvc1.2.4.L150.90", ""},
	{"Dolby Vision of level 14", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 14, 1)), "hvc1.2.4.L150.90", ""},
	{"Dolby Vision of level 33", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 33, 1)), "hvc1.2.4.L150.90", ""},
	{"Dolby Vision of another profile", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvcC", 7, 6, 1)), "hvc1.2.4.L150.90", ""},
	{"a short dvvC", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), mp4Box("dvvC", dolbyBox("dvvC", 8, 6, 1)[boxHead:][:23])), "hvc1.2.4.L150.90", ""},
	{"the first of two dvvC", false, pictureEntry("hvc1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 7, 6, 1), dolbyBox("dvvC", 8, 6, 1)), "hvc1.2.4.L150.90", ""},
	{"Dolby Vision alone", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC), dolbyBox("dvcC", 5, 7, 0)), "dvh1.05.07", ""},
	{"Dolby Vision alone in dvvC", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 5, 13, 0)), "dvh1.05.13", ""},
	{"Dolby Vision alone of level 0", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC), dolbyBox("dvcC", 5, 0, 0)), "", ""},
	{"Dolby Vision alone of level 14", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC), dolbyBox("dvcC", 5, 14, 0)), "", ""},
	{"dvh1 of another profile", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC), dolbyBox("dvvC", 8, 7, 1)), "", ""},
	{"dvh1 without Dolby Vision", false, pictureEntry("dvh1", mp4Box("hvcC", hvcC)), "", ""},

	{"AV1", false, pictureEntry("av01", mp4Box("av1C", av1C)), "av01.0.08M.10.0.112.01.01.01.0", ""},
	{"AV1 in SDR", false, pictureEntry("av01", mp4Box("av1C", with(av1C, 2, 0x4c)), mp4Box("colr", []byte("nclx\x00\x01\x00\x01\x00\x01\x00"))), "av01.0.08M.10", ""},
	{"AV1 whose colours are open", false, pictureEntry("av01", mp4Box("av1C", with(av1C, 2, 0x4c)), mp4Box("colr", []byte("nclx\x00\x02\x00\x02\x00\x02\x00"))), "av01.0.08M.10", ""},
	{"AV1 in grey without colours", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 0, 0x1c, 0})), "av01.0.00M.08.1.110.01.01.01.0", ""},
	{"AV1 as 4:4:4 without colours", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 1<<5 | 8, 0x40, 0})), "av01.1.08M.10.0.000.01.01.01.0", ""},
	{"AV1 with 12 bits in the wrong profile", false, pictureEntry("av01", mp4Box("av1C", with(av1C, 2, 0x6c))), "", ""},
	{"AV1 with 12 bits that are not high", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 2<<5 | 8, 0x2c, 0})), "", ""},
	{"AV1 of a level without a high tier", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 7, 0x8c, 0})), "", ""},
	{"AV1 of the first level with a high tier", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 8, 0x8c, 0})), "av01.0.08H.08", ""},
	{"AV1 with colours", false, pictureEntry("av01", mp4Box("colr", hdr10), mp4Box("av1C", av1C)), "av01.0.08M.10.0.112.09.16.09.0", ""},
	{
		"AV1 as RGB with 12 bits", false,
		pictureEntry("av01", mp4Box("av1C", []byte{0x81, 2<<5 | 31, 0xe3, 0}), mp4Box("colr", []byte("nclx\x00\x01\x00\x0d\x00\x00\x80"))),
		"av01.2.31H.12.0.000.01.13.00.1", "",
	},
	{"AV1 in grey", false, pictureEntry("av01", mp4Box("av1C", []byte{0x81, 0, 0x1c, 0}), mp4Box("colr", hdr10)), "av01.0.00M.08.1.110.09.16.09.0", ""},
	{"AV1 with a colour profile", false, pictureEntry("av01", mp4Box("av1C", av1C), mp4Box("colr", []byte("prof12345678"))), "av01.0.08M.10.0.112.01.01.01.0", ""},
	{"AV1 with a short colr", false, pictureEntry("av01", mp4Box("av1C", av1C), mp4Box("colr", hdr10[:10])), "av01.0.08M.10.0.112.01.01.01.0", ""},
	{"AV1 with colours that cannot be", false, pictureEntry("av01", mp4Box("av1C", av1C), mp4Box("colr", with(hdr10, 4, 1))), "", ""},
	{"AV1 of profile 3", false, pictureEntry("av01", mp4Box("av1C", with(av1C, 1, 3<<5))), "", ""},
	{"av1C of another version", false, pictureEntry("av01", mp4Box("av1C", with(av1C, 0, 0x82))), "", ""},
	{"a short av1C", false, pictureEntry("av01", mp4Box("av1C", av1C[:3]), dolbyBox("dvvC", 10, 6, 1)), "", ""},
	{"AV1 with Dolby Vision", false, pictureEntry("av01", mp4Box("av1C", av1C), dolbyBox("dvvC", 10, 6, 1)), "av01.0.08M.10.0.112.01.01.01.0", "dav1.10.06/db1p"},
	{"AV1 with Dolby Vision alone", false, pictureEntry("av01", mp4Box("av1C", av1C), dolbyBox("dvvC", 10, 6, 0)), "av01.0.08M.10.0.112.01.01.01.0", ""},

	{"VP9", false, pictureEntry("vp09", mp4Box("vpcC", vpcC)), "vp09.02.51.10.01.09.16.09.00", ""},
	{"VP9 in SDR", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 4, 0, 10, 8<<4|2, 1, 1, 1))), "vp09.00.10.08", ""},
	{"VP9 whose colours are open", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 7, 2, 2, 2))), "vp09.02.51.10", ""},
	{"VP9 with one open colour", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 9, 2))), "vp09.02.51.10.01.09.16.02.00", ""},
	{"VP9 in full range", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 6, 10<<4|3, 2, 2, 2))), "vp09.02.51.10.01.01.01.01.01", ""},
	{"VP9 as 4:4:4", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 4, 1, 20, 8<<4|3<<1, 1, 13, 0))), "vp09.01.20.08.03.01.13.00.00", ""},
	{"VP9 as 4:4:4 in the wrong profile", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 6, 10<<4|3<<1))), "", ""},
	{"VP9 with 10 bits in the wrong profile", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 4, 0))), "", ""},
	{"VP9 with colours that cannot be", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 7, 100))), "", ""},
	{"vpcC of another version", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 0, 0))), "", ""},
	{"VP9 without a level", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 5, 0))), "", ""},
	{"VP9 of a level that it does not have", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 5, 99))), "", ""},
	{"VP9 whose profile is unknown", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 4, 157))), "", ""},
	{"VP9 with 9 bits", false, pictureEntry("vp09", mp4Box("vpcC", with(vpcC, 6, 9<<4|2))), "", ""},
	{"a short vpcC", false, pictureEntry("vp09", mp4Box("vpcC", vpcC[:11])), "", ""},
	{"MPEG-4", false, pictureEntry("mp4v", esds(0x20, 0, 0)), "", ""},

	{"AAC", true, aacSound, "mp4a.40.2", ""},
	{"AAC with a long type", true, soundEntry("mp4a", esds(0x40, 0xf9, 0x40)), "mp4a.40.42", ""},
	{"AAC with the longest type", true, soundEntry("mp4a", esds(0x40, 0xff, 0xe0)), "mp4a.40.95", ""},
	{"AAC of type 0", true, soundEntry("mp4a", esds(0x40, 0, 0x10)), "", ""},
	{"AAC without a description", true, soundEntry("mp4a", esds(0x40)), "", ""},
	{"AAC with a short description", true, soundEntry("mp4a", esds(0x40, 0x11)), "", ""},
	{"MP3", true, soundEntry("mp4a", esds(0x6B)), "mp4a.6B", ""},
	{"MP3 of MPEG-2", true, soundEntry("mp4a", esds(0x69)), "mp4a.69", ""},
	{"Vorbis", true, soundEntry("mp4a", esds(0xDD, 1, 2)), "", ""},
	{"the first of two esds", true, soundEntry("mp4a", esds(0x6B), esds(0x69)), "mp4a.6B", ""},
	{"mp4a without esds", true, soundEntry("mp4a"), "", ""},
	{"an empty esds", true, soundEntry("mp4a", mp4Box("esds")), "", ""},
	{"esds with short sizes", true, soundEntry("mp4a", mp4Box("esds", make([]byte, 4), []byte{3, 18, 0, 2, 0, 4, 13, 0x6B}, make([]byte, 12))), "mp4a.6B", ""},
	{"esds with a size that is too large", true, soundEntry("mp4a", mp4Box("esds", make([]byte, 4), []byte{3, 19, 0, 2, 0, 4, 13, 0x6B}, make([]byte, 12))), "", ""},
	{"esds with a size that does not end", true, soundEntry("mp4a", mp4Box("esds", make([]byte, 4), []byte{3, 0x80, 0x80, 0x80, 0x80, 18, 0, 2, 0, 4, 13, 0x6B}, make([]byte, 12))), "", ""},
	{"esds with more fields", true, soundEntry("mp4a", esdsOf(append([]byte{0, 2, 0x80}, tagged(4, make([]byte, 13)...)...))), "", ""},
	{"esds with a short decoder", true, soundEntry("mp4a", esdsOf(append([]byte{0, 2, 0}, tagged(4, with(make([]byte, 12), 0, 0x6B)...)...))), "", ""},
	{"AC-3", true, soundEntry("ac-3"), "ac-3", ""},
	{"E-AC-3", true, soundEntry("ec-3", mp4Box("dec3")), "ec-3", ""},
	{"Opus", true, soundEntry("Opus"), "Opus", ""},
	{"FLAC", true, soundEntry("fLaC"), "fLaC", ""},
	{"TrueHD", true, soundEntry("mlpa"), "", ""},

	// MP4 can give a track a codec of the other kind.
	{"a film with sound", false, aacSound, "", ""},
	{"a film with AC-3", false, soundEntry("ac-3"), "", ""},
	{"a sound with pictures", true, pictureEntry("avc1", mp4Box("avcC", avcC)), "", ""},
	{"a sound with Dolby Vision", true, dolbyFilm, "", ""},
}

// Each name is made from the sample entry of its track, and the other track has its own.
func TestCodecNames(t *testing.T) {
	for _, c := range namedCodecs {
		t.Run(c.name, func(t *testing.T) {
			film, sound := c.entry, aacSound
			want := []TrackCodec{{0, c.codec, c.supplemental}, {2, "mp4a.40.2", ""}}
			if c.sound {
				film, sound = dolbyFilm, c.entry
				want = []TrackCodec{{0, "hvc1.2.4.L150.90", "dvh1.08.06/db1p"}, {2, c.codec, ""}}
			}
			moov := slices.Concat(describedTrack(1, film), describedTrack(3, sound))
			if got := codecsOf(moov, filmTracks); !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
			if got := codecsOf(moov, soundTracks); !reflect.DeepEqual(got, want[1:]) {
				t.Errorf("without the film: got %+v, want %+v", got, want[1:])
			}
		})
	}
}

// A header that names nothing, or has damaged boxes inside a track, is still a good header.
func TestHeadersWithoutNames(t *testing.T) {
	stsd := func(content ...[]byte) []byte {
		return mp4Box("trak", tkhd(3), mp4Box("mdia", mp4Box("minf", mp4Box("stbl", mp4Box("stsd", content...)))))
	}
	damaged := func(size uint32) []byte { return binary.BigEndian.AppendUint32(nil, size) }
	for name, c := range map[string]struct {
		sound []byte
		want  string
	}{
		"no mdia":                      {mp4Box("trak", tkhd(3)), ""},
		"an empty mdia":                {mp4Box("trak", tkhd(3), mp4Box("mdia")), ""},
		"an empty stsd":                {stsd(), ""},
		"no sample entry":              {stsd(numbers(0, 0)), ""},
		"bytes behind no entry":        {stsd(numbers(0, 0), aacSound), ""},
		"an entry behind a short one":  {stsd(numbers(0, 2), mp4Box("mp4a"), aacSound), ""},
		"a short sample entry":         {stsd(numbers(0, 1), mp4Box("ac-3", make([]byte, soundFields-1))), ""},
		"a sample entry cut off":       {stsd(numbers(0, 1), aacSound[:len(aacSound)-1]), ""},
		"a sample entry of any size":   {stsd(numbers(0, 1), damaged(math.MaxUint32), []byte("mp4a")), ""},
		"a sample entry of no size":    {stsd(numbers(0, 1), damaged(0), []byte("mp4a")), ""},
		"garbage in a sample entry":    {stsd(numbers(0, 1), soundEntry("mp4a", []byte("garbage"))), ""},
		"garbage behind the esds":      {stsd(numbers(0, 1), soundEntry("mp4a", esds(0x6B), []byte("garbage"))), "mp4a.6B"},
		"two sample entries":           {describedTrack(3, soundEntry("ac-3"), aacSound), "ac-3"},
		"a quotation mark in its name": {describedTrack(3, soundEntry("\",\n ")), ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := boxes{header: true, tracks: []uint32{1, 3}}
			if err := b.add(describedHeader(describedTrack(1, dolbyFilm), c.sound)); err != nil {
				t.Fatal(err)
			}
			if err := b.end(); err != nil {
				t.Fatal(err)
			}
			want := []TrackCodec{{0, "hvc1.2.4.L150.90", "dvh1.08.06/db1p"}, {2, c.want, ""}}
			if got := codecsOf(b.moov, filmTracks); !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}
