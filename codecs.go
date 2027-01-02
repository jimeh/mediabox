package mediabox

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
)

// The names of codecs are made from the boxes of the finished header, as RFC 6381 and the
// standard of each codec say. So they always fit to what a player gets. A box that is missing,
// too short or odd gives no name, and never an error, because a header without names is still
// a good one.
//
// Only numbers get into a name. The text of a box only chooses between fixed forms.

// The fixed fields of a sample entry, in front of its boxes.
const (
	pictureFields = 78
	soundFields   = 28
)

// dolbyLevels is the highest level of Dolby Vision.
const dolbyLevels = 13

// codecsOf names the codec of each track in the moov of a header.
func codecsOf(moov []byte, tracks Tracks) []TrackCodec {
	traks := map[uint32][]byte{}
	_ = children(moov, func(kind string, body []byte) error {
		if kind == "trak" {
			if id, err := trackID(body); err == nil {
				traks[id] = body
			}
		}
		return nil
	})
	var codecs []TrackCodec
	if !tracks.NoFilm {
		film := TrackCodec{Stream: *tracks.Film}
		film.Codec, film.Supplemental = nameFilm(sampleEntry(traks[uint32(film.Stream+1)], pictureFields))
		codecs = append(codecs, film)
	}
	for _, stream := range tracks.Sound {
		codecs = append(codecs, TrackCodec{
			Stream: stream, Codec: nameSound(sampleEntry(traks[uint32(stream+1)], soundFields)),
		})
	}
	return codecs
}

// firstBox returns the body of the first box of one of these kinds, or nil.
func firstBox(body []byte, kinds ...string) []byte {
	var found []byte
	_ = children(body, func(kind string, body []byte) error {
		if found == nil && slices.Contains(kinds, kind) {
			found = body
		}
		return nil
	})
	return found
}

// sampleEntry returns the kind of the first sample entry of a trak, and the boxes behind its
// fixed fields. If that one is odd, a later one does not replace it.
func sampleEntry(trak []byte, fields int) (kind string, boxes []byte) {
	body := trak
	for _, kind := range []string{"mdia", "minf", "stbl", "stsd"} {
		body = firstBox(body, kind)
	}
	const head = 8 // the version, and the number of entries
	if len(body) < head || binary.BigEndian.Uint32(body[4:]) == 0 {
		return "", nil
	}
	first := true
	_ = children(body[head:], func(name string, body []byte) error {
		if first && len(body) >= fields {
			kind, boxes = name, body[fields:]
		}
		first = false
		return nil
	})
	return kind, boxes
}

func nameFilm(entry string, boxes []byte) (codec, supplemental string) {
	switch entry {
	case "avc1":
		return nameAVC(firstBox(boxes, "avcC")), ""
	case "hvc1":
		codec = nameHEVC(firstBox(boxes, "hvcC"))
		supplemental = nameDolby("dvh1", 8, boxes)
	case "dvh1":
		return nameDolby(entry, 5, boxes), ""
	case "av01":
		codec = nameAV1(firstBox(boxes, "av1C"), firstBox(boxes, "colr"))
		supplemental = nameDolby("dav1", 10, boxes)
	case "vp09":
		return nameVP9(firstBox(boxes, "vpcC")), ""
	}
	if codec == "" {
		return "", "" // there is nothing to supplement
	}
	return codec, supplemental
}

func nameSound(entry string, boxes []byte) string {
	switch entry {
	case "mp4a":
		return nameMPEG4(firstBox(boxes, "esds"))
	case "ac-3":
		return "ac-3"
	case "ec-3":
		return "ec-3"
	case "Opus":
		return "Opus"
	case "fLaC":
		return "fLaC"
	}
	return ""
}

func nameAVC(avcC []byte) string {
	if len(avcC) < 7 || avcC[0] != 1 || avcC[1] == 0 || avcC[3] == 0 {
		return ""
	}
	return fmt.Sprintf("avc1.%x", avcC[1:4])
}

// nameHEVC follows ISO 14496-15, E.3.
func nameHEVC(hvcC []byte) string {
	if len(hvcC) < 23 || hvcC[0] != 1 {
		return ""
	}
	profile, level := hvcC[1]&31, hvcC[12]
	if profile == 0 || level == 0 {
		return ""
	}
	space, tier := []string{"", "A", "B", "C"}[hvcC[1]>>6], "L"
	if hvcC[1]&32 != 0 {
		tier = "H"
	}
	// The flags of the profiles that it is compatible with are written from the last to the first.
	name := fmt.Sprintf("hvc1.%s%d.%X.%s%d", space, profile, bits.Reverse32(binary.BigEndian.Uint32(hvcC[2:])), tier, level)
	for _, constraints := range bytes.TrimRight(hvcC[6:12], "\x00") {
		name += fmt.Sprintf(".%X", constraints)
	}
	return name
}

// nameAV1 follows the standard for AV1 in MP4.
func nameAV1(av1C, colr []byte) string {
	if len(av1C) < 4 || av1C[0] != 0x81 {
		return ""
	}
	profile, level := av1C[1]>>5, av1C[1]&31
	flag := func(bit int) byte { return av1C[2] >> bit & 1 }
	tier, depth := "M", 8+2*flag(6)
	if flag(7) != 0 {
		tier = "H"
	}
	if flag(5) != 0 {
		depth += 2
	}
	const highTier = 8 // the first level that has one
	if profile > 2 || tier == "H" && level < highTier || flag(5) != 0 && (profile != 2 || flag(6) == 0) {
		return ""
	}
	position := byte(0) // of the colours, which only 4:2:0 has
	if flag(3) != 0 && flag(2) != 0 {
		position = av1C[2] & 3
	}
	colours, known := sdr, true
	if len(colr) >= 11 && string(colr[:4]) == "nclx" {
		colours, known = coloursOf(binary.BigEndian.Uint16(colr[4:]), binary.BigEndian.Uint16(colr[6:]), binary.BigEndian.Uint16(colr[8:]), colr[10]>>7)
	}
	if !known {
		return ""
	}
	return fmt.Sprintf("av01.%d.%02d%s.%02d", profile, level, tier, depth) +
		unlessUsual(fmt.Sprintf(".%d.%d%d%d.%s.%d", flag(4), flag(3), flag(2), position, colours.codes, colours.full), ".0.110.01.01.01.0")
}

// vp9Levels are the levels that VP9 has, as its header writes them.
var vp9Levels = []byte{10, 11, 20, 21, 30, 31, 40, 41, 50, 51, 52, 60, 61, 62}

// nameVP9 follows the standard for VP9 in MP4.
func nameVP9(vpcC []byte) string {
	if len(vpcC) < 12 || vpcC[0] != 1 {
		return ""
	}
	profile, level, depth, chroma := vpcC[4], vpcC[5], vpcC[6]>>4, vpcC[6]>>1&7
	if profile > 3 || !slices.Contains(vp9Levels, level) || chroma > 3 {
		return ""
	}
	// Each profile has its own depths and kinds of chroma. The first two are 4:2:0.
	if deep := profile >= 2; deep && depth != 10 && depth != 12 || !deep && depth != 8 || (profile%2 == 0) != (chroma < 2) {
		return ""
	}
	colours, known := coloursOf(uint16(vpcC[7]), uint16(vpcC[8]), uint16(vpcC[9]), vpcC[6]&1)
	if !known {
		return ""
	}
	return fmt.Sprintf("vp09.%02d.%02d.%02d", profile, level, depth) +
		unlessUsual(fmt.Sprintf(".%02d.%s.%02d", chroma, colours.codes, colours.full), ".01.01.01.01.00")
}

// colours are the last fields in the names of AV1 and VP9: the primaries, the transfer and the matrix,
// and 1 if they use the full range.
type colours struct {
	codes string
	full  byte
}

var sdr = colours{codes: "01.01.01"} // BT.709

// coloursOf returns what a name says about colours, or false if they do not fit into one. If the header
// leaves all of them open, they are BT.709, as both standards say.
func coloursOf(primaries, transfer, matrix uint16, full byte) (colours, bool) {
	const open = 2
	if primaries == open && transfer == open && matrix == open {
		return colours{sdr.codes, full}, true
	}
	return colours{fmt.Sprintf("%02d.%02d.%02d", primaries, transfer, matrix), full}, max(primaries, transfer, matrix) <= 99
}

// unlessUsual returns the last fields of a name, or nothing if they are what a name without them stands for.
func unlessUsual(fields, usual string) string {
	if fields == usual {
		return ""
	}
	return fields
}

// nameDolby names Dolby Vision if it has this profile. One that can also be played without it has
// to say how that looks.
func nameDolby(entry string, profile byte, boxes []byte) string {
	record := firstBox(boxes, "dvcC", "dvvC")
	if len(record) < 24 || record[2]>>1 != profile {
		return ""
	}
	level := record[2]&1<<5 | record[3]>>3
	if level == 0 || level > dolbyLevels {
		return ""
	}
	name := fmt.Sprintf("%s.%02d.%02d", entry, profile, level)
	if profile == 5 {
		return name
	}
	switch record[4] >> 4 {
	case 1:
		return name + "/db1p"
	case 2:
		return name + "/db2g"
	case 4:
		return name + "/db4h"
	}
	return ""
}

// nameMPEG4 names the sound of an esds.
func nameMPEG4(esds []byte) string {
	const (
		elementary, decoder, specific = 3, 4, 5 // the tags of the descriptors
		mpeg4, mpeg2Layer3, layer3    = 0x40, 0x69, 0x6B
	)
	if len(esds) < 4 {
		return ""
	}
	stream := descriptor(esds[4:], elementary)
	if len(stream) < 3 || stream[2]&0xe0 != 0 { // with more fields, which the muxer never writes
		return ""
	}
	config := descriptor(stream[3:], decoder)
	if len(config) < 13 {
		return ""
	}
	switch config[0] {
	case mpeg2Layer3:
		return "mp4a.69"
	case layer3:
		return "mp4a.6B"
	case mpeg4:
		description := descriptor(config[13:], specific)
		if len(description) < 2 {
			return ""
		}
		object := binary.BigEndian.Uint16(description) >> 11
		if object == 31 {
			object = 32 + binary.BigEndian.Uint16(description)>>5&63
		}
		if object == 0 {
			return ""
		}
		return fmt.Sprintf("mp4a.40.%d", object)
	}
	return ""
}

// descriptor returns the content of the descriptor at the start of data, or nil if it has another
// tag or is not complete.
func descriptor(data []byte, tag byte) []byte {
	if len(data) == 0 || data[0] != tag {
		return nil
	}
	size := 0
	for i, b := range data[1:min(5, len(data))] { // its size has at most 4 bytes of 7 bits
		size = size<<7 | int(b&0x7f)
		if b&0x80 == 0 {
			if content := data[i+2:]; size <= len(content) {
				return content[:size]
			}
			return nil
		}
	}
	return nil
}
