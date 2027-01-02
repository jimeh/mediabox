package mediabox

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
)

// These errors end up in the text of an *Error, like those of records.
var (
	errBox      = errors.New("a box of MP4 that is not valid or not allowed here")
	errBoxOrder = errors.New("a box of MP4 in the wrong order")
	errBoxTrack = errors.New("a track of MP4 that the part does not have")
	errBoxData  = errors.New("samples of MP4 outside of their data")
)

const (
	boxHead = 8
	// maxHead is the largest header or head of a fragment. The module writes each from a
	// buffer that is smaller.
	maxHead = 1 << 20
)

// boxes checks the outer boxes of a part while it comes in pieces. A header has one
// ftyp and one moov, and a segment has fragments, each with one moof and one mdat. The
// zero value is for a segment.
//
// A header is only returned at its end, and the head of a fragment before its data.
type boxes struct {
	header bool
	tracks []uint32 // the IDs that the part has
	held   []byte   // the boxes that are not returned yet
	at     int      // where the one that is not complete starts in held
	found  int      // how many boxes of a header there were
	moov   []byte   // of a header, without its head
	data   int64    // what is missing of the mdat
	runs   sampleRange
	out    []byte
}

// sampleRange is the part of a fragment that has its samples, from the start of the moof.
type sampleRange struct{ start, end int64 }

// add takes the next bytes.
func (b *boxes) add(data []byte) error {
	for len(data) > 0 {
		if b.data > 0 {
			n := int(min(b.data, int64(len(data))))
			b.out = append(b.out, data[:n]...)
			b.data -= int64(n)
			data = data[n:]
			continue
		}
		missing, err := b.missing()
		if err != nil {
			return err
		}
		n := min(missing, len(data))
		b.held = append(b.held, data[:n]...)
		data = data[n:]
		if missing, err = b.missing(); err != nil {
			return err
		}
		if missing > 0 {
			continue
		}
		if err := b.box(); err != nil {
			return err
		}
	}
	return nil
}

// missing returns how many bytes the next box still needs before box can look at it.
func (b *boxes) missing() (int, error) {
	box := b.held[b.at:]
	if len(box) < boxHead {
		return boxHead - len(box), nil
	}
	size, kind := binary.BigEndian.Uint32(box), string(box[4:boxHead])
	if size < boxHead {
		return 0, errBox // also the two special sizes, which the module never uses
	}
	if kind == "mdat" {
		return 0, nil
	}
	if size > maxHead {
		return 0, errBox
	}
	return int(size) - len(box), nil
}

// box looks at the box that starts at b.at, which is complete except for the data of an
// mdat.
func (b *boxes) box() error {
	box := b.held[b.at:]
	kind, body := string(box[4:boxHead]), box[boxHead:]
	if b.header {
		b.found++
		b.at = len(b.held)
		switch {
		case b.found == 1 && kind == "ftyp":
			return nil
		case b.found == 2 && kind == "moov":
			b.moov = body
			return b.film(body)
		}
		return errBoxOrder
	}
	switch {
	case b.at == 0 && kind == "moof":
		b.at = len(b.held)
		return b.fragment(body)
	case b.at > 0 && kind == "mdat":
		size := int64(binary.BigEndian.Uint32(box))
		if b.runs.start < int64(len(b.held)) || b.runs.end > int64(b.at)+size {
			return errBoxData
		}
		b.out = append(b.out, b.held...)
		b.held, b.at = b.held[:0], 0
		b.data = size - boxHead
		return nil
	}
	return errBoxOrder
}

// end says if the part may end here.
func (b *boxes) end() error {
	if len(b.held) != b.at || b.data > 0 {
		return errBox
	}
	if b.header {
		if b.found != 2 {
			return errBoxOrder
		}
		b.out, b.held = b.held, nil
		return nil
	}
	if b.at > 0 {
		return errBoxOrder
	}
	return nil
}

// take returns the bytes that were checked since the last call. They are valid until the
// next add.
func (b *boxes) take() []byte {
	out := b.out
	b.out = b.out[:0]
	return out
}

// children calls a function for each box in the body of another one.
func children(body []byte, visit func(kind string, body []byte) error) error {
	for len(body) > 0 {
		if len(body) < boxHead {
			return errBox
		}
		size := uint64(binary.BigEndian.Uint32(body))
		if size < boxHead || size > uint64(len(body)) {
			return errBox
		}
		if err := visit(string(body[4:boxHead]), body[boxHead:size]); err != nil {
			return err
		}
		body = body[size:]
	}
	return nil
}

// film checks that a moov has exactly the tracks of the part, and that each can have
// fragments.
func (b *boxes) film(body []byte) error {
	var tracks, extended []uint32
	extensions := 0
	err := children(body, func(kind string, body []byte) error {
		switch kind {
		case "trak":
			id, err := trackID(body)
			tracks = append(tracks, id)
			return err
		case "mvex":
			extensions++
			return children(body, func(kind string, body []byte) error {
				if kind != "trex" {
					return nil
				}
				if len(body) < 8 {
					return errBox
				}
				extended = append(extended, binary.BigEndian.Uint32(body[4:]))
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	if extensions != 1 {
		return errBox
	}
	if !slices.Equal(tracks, b.tracks) || !slices.Equal(extended, b.tracks) {
		return errBoxTrack
	}
	return nil
}

// trackID returns the ID that a trak has in its one tkhd.
func trackID(body []byte) (uint32, error) {
	var id uint32
	found := 0
	err := children(body, func(kind string, body []byte) error {
		if kind != "tkhd" {
			return nil
		}
		found++
		at := 12 // behind the flags and two times
		if len(body) > 0 && body[0] == 1 {
			at = 20
		}
		if len(body) < at+4 {
			return errBox
		}
		id = binary.BigEndian.Uint32(body[at:])
		return nil
	})
	if err == nil && found != 1 {
		err = errBox
	}
	return id, err
}

// fragment checks a moof, and finds where its samples are.
func (b *boxes) fragment(body []byte) error {
	b.runs = sampleRange{start: math.MaxInt64}
	first, last := true, uint32(0)
	err := children(body, func(kind string, body []byte) error {
		if first {
			first = false
			if kind != "mfhd" || len(body) != 8 {
				return errBox
			}
			return nil
		}
		if kind != "traf" {
			return errBox
		}
		track, err := b.trackFragment(body)
		if err != nil {
			return err
		}
		if track <= last || !slices.Contains(b.tracks, track) {
			return errBoxTrack
		}
		last = track
		return nil
	})
	if err == nil && b.runs.end == 0 {
		err = errBox
	}
	return err
}

// The flags of a tfhd and a trun say which fields follow.
const (
	tfhdDescription   = 0x000002
	tfhdDuration      = 0x000008
	tfhdSize          = 0x000010
	tfhdFlags         = 0x000020
	tfhdEmpty         = 0x010000
	tfhdBaseIsMoof    = 0x020000
	trunDataOffset    = 0x000001
	trunFirstFlags    = 0x000004
	trunSampleSize    = 0x000200
	trunSampleFields  = 0x000f00
	trunDurationField = 0x000100
)

// trackFragment returns the ID of the track.
func (b *boxes) trackFragment(body []byte) (uint32, error) {
	var track uint32
	size := int64(-1) // of each sample, if the track says it
	timed := false
	err := children(body, func(kind string, body []byte) error {
		if len(body) < 8 {
			return errBox
		}
		flags := binary.BigEndian.Uint32(body) & 0xffffff
		switch {
		case kind == "tfhd" && track == 0:
			// Without the first of these, the places of the samples count from elsewhere.
			if flags&tfhdBaseIsMoof == 0 || flags&^(tfhdBaseIsMoof|tfhdDescription|tfhdDuration|tfhdSize|tfhdFlags|tfhdEmpty) != 0 {
				return errBox
			}
			track = binary.BigEndian.Uint32(body[4:])
			at := 8
			for _, field := range []uint32{tfhdDescription, tfhdDuration, tfhdSize, tfhdFlags} {
				if flags&field == 0 {
					continue
				}
				if len(body) < at+4 {
					return errBox
				}
				if field == tfhdSize {
					size = int64(binary.BigEndian.Uint32(body[at:]))
				}
				at += 4
			}
			if len(body) != at || track == 0 {
				return errBox
			}
			return nil
		case kind == "tfdt" && track != 0 && !timed:
			// The muxer writes a time before 0 as a very large one, and no player reads that.
			if body[0] != 1 || len(body) != 12 || binary.BigEndian.Uint64(body[4:]) > math.MaxInt64 {
				return errBox
			}
			timed = true
			return nil
		case kind == "trun" && timed:
			return b.run(body, flags, size)
		}
		return errBox
	})
	if err == nil && !timed {
		err = errBox
	}
	return track, err
}

// run adds the samples of a trun, whose size is the given one unless the trun says it. That
// one is negative if it is not known, because then the header has it, which is not here.
func (b *boxes) run(body []byte, flags uint32, size int64) error {
	if flags&trunDataOffset == 0 || flags&^(trunDataOffset|trunFirstFlags|trunSampleFields) != 0 || len(body) < 12 {
		return errBox
	}
	count, start := binary.BigEndian.Uint32(body[4:]), int64(int32(binary.BigEndian.Uint32(body[8:])))
	body = body[12:]
	if flags&trunFirstFlags != 0 {
		if len(body) < 4 {
			return errBox
		}
		body = body[4:]
	}
	length := 0
	for field := uint32(trunDurationField); field&trunSampleFields != 0; field <<= 1 {
		if flags&field != 0 {
			length += 4
		}
	}
	if count == 0 || uint64(len(body)) != uint64(count)*uint64(length) {
		return errBox
	}
	end := start
	if flags&trunSampleSize == 0 {
		if size < 0 {
			return errBox
		}
		// An mdat has less than 4 GiB. The product of both can be too large for an int64.
		if size > 0 && int64(count) > math.MaxUint32/size {
			return errBoxData
		}
		end += int64(count) * size
	} else {
		at := 0
		if flags&trunDurationField != 0 {
			at = 4
		}
		for ; at < len(body); at += length {
			end += int64(binary.BigEndian.Uint32(body[at:]))
		}
	}
	// The sizes come from a head of at most maxHead bytes, so their sum cannot overflow.
	b.runs.start, b.runs.end = min(b.runs.start, start), max(b.runs.end, end)
	return nil
}
