package testmedia

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"testing"
)

// sample is a packet of a fragmented MP4 file, as its boxes describe it. The times are
// in units of the track, and shown is without what the edit list hides.
type sample struct {
	shown, decoded, duration int64
	hash                     string
	segment                  int // in which call of add it came
}

// track is one of a fragmented MP4 file.
type track struct {
	kind    string // "vide" or "soun"
	scale   int64
	hidden  int64 // the time at which the edit list starts
	samples []sample
}

// ms is a time in milliseconds.
func (t *track) ms(at int64) float64 { return float64(at) * 1000 / float64(t.scale) }

// joined reads what a header and segments say, without FFmpeg, whose reading has faults
// of its own.
type joined struct {
	t      *testing.T
	tracks map[uint32]*track
}

// inside calls a function for each box in data.
func (j *joined) inside(data []byte, visit func(kind string, body []byte)) {
	j.t.Helper()
	for _, b := range boxes(j.t, data) {
		visit(b.kind, data[b.start+8:b.end])
	}
}

// wide reads a number that has 64 bits in version 1 of a box, and returns where the next
// one is.
func wide(body []byte, at int) (int64, int) {
	if body[0] == 1 {
		return int64(binary.BigEndian.Uint64(body[at:])), at + 8
	}
	return int64(binary.BigEndian.Uint32(body[at:])), at + 4
}

func readHeader(t *testing.T, header []byte) *joined {
	t.Helper()
	j := &joined{t: t, tracks: map[uint32]*track{}}
	j.inside(header, func(kind string, body []byte) {
		if kind != "moov" {
			return
		}
		j.inside(body, func(kind string, body []byte) {
			if kind == "trak" {
				j.track(body)
			}
		})
	})
	return j
}

func (j *joined) track(body []byte) {
	t := &track{}
	var visit func(kind string, body []byte)
	visit = func(kind string, body []byte) {
		switch kind {
		case "mdia", "edts":
			j.inside(body, visit)
		case "tkhd":
			_, at := wide(body, 4)
			_, at = wide(body, at)
			j.tracks[binary.BigEndian.Uint32(body[at:])] = t
		case "mdhd":
			_, at := wide(body, 4)
			_, at = wide(body, at)
			t.scale = int64(binary.BigEndian.Uint32(body[at:]))
		case "hdlr":
			t.kind = string(body[8:12])
		case "elst":
			if count := binary.BigEndian.Uint32(body[4:]); count != 1 {
				j.t.Errorf("the edit list has %d entries", count)
			}
			_, at := wide(body, 8)
			t.hidden, _ = wide(body, at)
		}
	}
	j.inside(body, visit)
}

// add takes the next segment.
func (j *joined) add(number int, data []byte) {
	j.t.Helper()
	for _, b := range boxes(j.t, data) {
		if b.kind == "moof" {
			j.inside(data[b.start+8:b.end], func(kind string, body []byte) {
				if kind == "traf" {
					j.fragment(number, data[b.start:], body)
				}
			})
		}
	}
}

// fragment reads the samples of a traf. Their places count from the start of data.
func (j *joined) fragment(number int, data, body []byte) {
	var t *track
	var time, duration, size int64
	j.inside(body, func(kind string, body []byte) {
		flags := binary.BigEndian.Uint32(body) & 0xffffff
		at := 8
		next := func() int64 {
			at += 4
			return int64(binary.BigEndian.Uint32(body[at-4:]))
		}
		switch kind {
		case "tfhd":
			t = j.tracks[binary.BigEndian.Uint32(body[4:])]
			if t == nil {
				j.t.Fatal("a segment has a track that the header does not have")
			}
			for bit, field := range map[uint32]*int64{0x8: &duration, 0x10: &size} {
				at = 8
				if bit == 0x10 && flags&0x8 != 0 {
					at += 4
				}
				if flags&bit != 0 {
					*field = next()
				}
			}
		case "tfdt":
			time, _ = wide(body, 4)
		case "trun":
			place := int64(int32(next()))
			if flags&0x4 != 0 {
				next()
			}
			for range binary.BigEndian.Uint32(body[4:]) {
				s := sample{decoded: time, duration: duration, segment: number}
				bytes, later := size, int64(0)
				if flags&0x100 != 0 {
					s.duration = next()
				}
				if flags&0x200 != 0 {
					bytes = next()
				}
				if flags&0x400 != 0 {
					next()
				}
				if flags&0x800 != 0 {
					later = int64(int32(next()))
				}
				sum := md5.Sum(data[place : place+bytes])
				s.hash, s.shown = hex.EncodeToString(sum[:]), time+later-t.hidden
				t.samples = append(t.samples, s)
				time, place = time+s.duration, place+bytes
			}
		}
	})
}

// uneven says where the time for decoding goes back or leaves a hole between two
// segments or fragments. Less than a packet cannot be one that is missing, so it is counted
// alone. In sound, already 1 ms is a click in Safari.
func (t *track) uneven() []string {
	var back, hole float64
	clicks := 0
	for i := 1; i < len(t.samples); i++ {
		a, b := t.samples[i-1], t.samples[i]
		step := t.ms(b.decoded - a.decoded - a.duration)
		back, hole = max(back, -step), max(hole, step)
		if step != 0 && math.Abs(step) < t.ms(a.duration) {
			clicks++
		}
	}
	var found []string
	if clicks > 0 {
		found = append(found, fmt.Sprintf("do not fit together in %d places", clicks))
	}
	if back > 2 {
		found = append(found, "goes back by "+about(back))
	}
	if hole > 2 {
		found = append(found, "leaves a hole of "+about(hole))
	}
	return found
}

// about rounds up to 10 ms, so that the list of differences does not depend on rounding.
func about(ms float64) string { return fmt.Sprintf("up to %d ms", (int(ms/10)+1)*10) }
