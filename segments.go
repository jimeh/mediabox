package mediabox

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

// Tracks are the streams that a part of a film has.
type Tracks struct {
	// Film is the number of the film. If it is nil, it is the one that FFmpeg finds
	// best, which is not a cover.
	Film *int
	// NoFilm asks for a part with only Sound, such as for a playlist of its own. The film
	// still says where segments begin and end, and has to be read, but is not in the
	// result. Everything else is as in a part with the film and the same Sound: the packets,
	// their times and the edit lists. MP4 does not have to be able to store the film then.
	NoFilm bool
	// Sound has the numbers of the audio streams, or nothing for a part without sound.
	Sound []int
}

// Part says what Engine.WriteHeader or Engine.WriteSegment has written.
type Part struct {
	// Tracks are the tracks that the part can have, with the number of the film. Sound
	// that MP4 cannot store is not in it, and in a header no sound of which the module
	// found no packet, if it needs one to describe it. The ID of a track in the MP4 is
	// the number of its stream plus 1. With NoFilm, Film is set too, and not in the part.
	Tracks Tracks
	// Start is where the playlist of the film starts, as KeyFrame.Start counts the time. It
	// is 0, or in MP4 a bit less, because decoding begins before the first picture is shown.
	// It is the same for the header and all segments, and for every choice of Sound and
	// NoFilm.
	Start time.Duration
	// Refused counts packets of a segment that the muxer did not take, such as those
	// with a time that cannot be right. The segment lacks them.
	Refused int
	// Cut means that reading ended before the end of the segment, because the file is
	// damaged or cut off. What comes after that is missing. It is not set if the file does
	// not tell that there was more. It is also set if only late sound of the segment could
	// have been there.
	Cut bool
	// Empty means that the segment has no packet, so nothing was written. Without the film,
	// that is usual where the sound has a gap, or has not begun or already ended. It is
	// never set for a header.
	Empty bool
	// Codecs are the names of the codecs in a header, first that of the film, if the part has
	// it, and then those of Tracks.Sound in the same order. It is nil for a segment.
	Codecs []TrackCodec
}

// TrackCodec is what a playlist for HLS says about the codec of a track, and what browsers want
// in MediaSource.isTypeSupported. Both names are made of numbers in the header that was written,
// and have a fixed form.
type TrackCodec struct {
	// Stream is the number of the stream.
	Stream int
	// Codec is a name for CODECS, such as "avc1.640028" or "mp4a.40.2". It is empty if the
	// codec has no name that is known, or the header does not say all that belongs to it.
	// MP2 has the name of MP3, because both have the same type in MP4. Engine.Probe tells the
	// two apart.
	Codec string
	// Supplemental is a name for SUPPLEMENTAL-CODECS, such as "dvh1.08.07/db1p". Only Dolby
	// Vision that is also played as HDR10, SDR or HLG has one.
	Supplemental string
}

// HeaderOptions are the options of Engine.WriteHeader.
type HeaderOptions struct {
	// Limits are those of DefaultLimits where they are zero.
	Limits Limits
	// Tracks are those that the segments shall have.
	Tracks Tracks
}

// SegmentOptions are the options of Engine.WriteSegment.
type SegmentOptions struct {
	// Limits are those of DefaultSegmentLimits for the size of the file where they are
	// zero.
	Limits Limits
	// Tracks have to be the Part.Tracks of the header. Otherwise a segment can have a
	// track that the header does not describe. Film can also be nil, and is the one of
	// Keys then.
	Tracks Tracks
	// Keys is the whole list of Engine.KeyFrames for the same file, made by the same
	// module.
	Keys *KeyFrames
	// From and To are indexes of Keys.Frames. The segment has the pictures from the
	// first one up to the second one, which is in the next segment. If To is the number
	// of key frames, the segment goes on to the end of the file. In a damaged file, a key
	// frame can have the same Time as the one before it. Then no segment can start or end
	// there. An edit list of an MP4 file can hide the end of the film. Nothing is shown of
	// a segment that starts there, which is at or behind Stream.End in the facts.
	From, To int
}

const (
	// soundLead is how much earlier than its picture sound can be stored.
	soundLead = time.Second
	// fragmentsEach leaves room for the numbers of the fragments of each segment, so
	// that they grow from one segment to the next.
	fragmentsEach = 1024
)

// WriteHeader writes the one header that fits all segments of a film with the same
// tracks. In a playlist for HLS, it is the EXT-X-MAP. It has no pictures or sound. The
// module reads the start of the file, until it can describe each track. If Tracks.NoFilm
// leaves nothing that MP4 can have, the run ends with ReasonUnsupported.
//
// The same file, options and module always give the same bytes. A header and segments
// only fit if the same module made them, see Version.ModuleSHA256.
//
// The error is an *Error, unless an argument is wrong, and then the Part is nil and
// nothing that was written can be used. The Report is always set. A run never waits for
// w longer than its limits allow. If w does not return then, its goroutine and the bytes
// that it got stay until it does, so w must stay usable until then.
//
// The package checks the outer boxes, but not what is in them. docs/segments.md says
// what to do before a browser gets them.
func (e *Engine) WriteHeader(ctx context.Context, source Source, w io.Writer, options HeaderOptions) (*Part, Report, error) {
	numbers, err := options.Tracks.numbers()
	if err != nil {
		return nil, e.report(options.Limits), err
	}
	return e.writePart(ctx, source, w, options.Limits, DefaultLimits(), newPartRecords(wire.JobHeader, options.Tracks, numbers))
}

// WriteSegment writes a part of a film between two key frames as fragments of MP4, which
// play behind the header of WriteHeader. Pictures and sound are copied and not
// converted. Each packet of the file is in exactly one segment, so segments that were
// made in any order and on different machines fit together.
//
// It has the sound that starts between the times of the two key frames. Times count from
// the start of the file, as in Facts. The file can store sound up to 30 seconds behind its
// picture.
//
// With Tracks.NoFilm, a segment has the same sound as one with the film, and reads as much.
//
// The module goes to the place that Keys has, and does not read the file from its start.
// If the list does not belong to the file, the run ends with ReasonInvalid, or the
// segment has wrong pictures. Everything else is as with WriteHeader. A segment can come
// without an error and still lack something, which Part says.
func (e *Engine) WriteSegment(ctx context.Context, source Source, w io.Writer, options SegmentOptions) (*Part, Report, error) {
	records, err := newSegmentRecords(options)
	if err != nil {
		return nil, e.report(options.Limits), err
	}
	return e.writePart(ctx, source, w, options.Limits, DefaultSegmentLimits(source.Size), records)
}

func (e *Engine) writePart(
	ctx context.Context, source Source, w io.Writer, limits, defaults Limits, records *records,
) (*Part, Report, error) {
	if w == nil {
		return nil, e.report(limits), errors.New("mediabox: the io.Writer is nil")
	}
	records.writer = w
	report, err := e.do(ctx, source, limits, defaults, records)
	if err != nil {
		return nil, report, err
	}
	return records.part, report, nil
}

// numbers returns the parameters that both jobs have.
func (t Tracks) numbers() ([]int64, error) {
	numbers := make([]int64, 1+wire.SoundSets+1)
	numbers[0] = wire.NotSet
	if t.Film != nil {
		if *t.Film < 0 || *t.Film >= wire.MaxStreams {
			return nil, errors.New("mediabox: Tracks.Film is not the number of a stream")
		}
		numbers[0] = int64(*t.Film)
	}
	for _, stream := range t.Sound {
		if stream < 0 || stream >= wire.MaxStreams {
			return nil, errors.New("mediabox: Tracks.Sound has what is not the number of a stream")
		}
		numbers[1+stream/64] |= 1 << (stream % 64)
	}
	if t.NoFilm {
		if len(t.Sound) == 0 {
			return nil, errors.New("mediabox: Tracks.NoFilm leaves nothing without Tracks.Sound")
		}
		numbers[1+wire.SoundSets] = 1
	}
	return numbers, nil
}

func newPartRecords(job wire.Job, tracks Tracks, numbers []int64) *records {
	r := newRecords(job, 0)
	r.wanted, r.parameters = tracks, numbers
	r.boxes.header = job == wire.JobHeader
	return r
}

func newSegmentRecords(options SegmentOptions) (*records, error) {
	keys, tracks := options.Keys, options.Tracks
	if keys == nil || options.From < 0 || options.From >= options.To || options.To > len(keys.Frames) {
		return nil, errors.New("mediabox: SegmentOptions.From and To are not two places of Keys, the first before the second")
	}
	for _, i := range []int{options.From, options.To} {
		if i > 0 && i < len(keys.Frames) && keys.Frames[i].Time == keys.Frames[i-1].Time {
			return nil, errors.New("mediabox: SegmentOptions.From or To is a key frame with the same Time as the one before it")
		}
	}
	if tracks.Film != nil && *tracks.Film != keys.Stream {
		return nil, errors.New("mediabox: SegmentOptions.Keys are those of another film than Tracks.Film")
	}
	tracks.Film = new(keys.Stream)
	numbers, err := tracks.numbers()
	if err != nil {
		return nil, err
	}
	from := keys.Frames[options.From]
	// The first segment also has the sound before its key frame, and the last one that
	// after the last picture.
	soundFrom, toTime, soundTo := int64(wire.NotSet), int64(wire.NotSet), int64(wire.NotSet)
	if options.From > 0 {
		soundFrom = from.Start.Microseconds()
	}
	if options.To < len(keys.Frames) {
		to := keys.Frames[options.To]
		toTime, soundTo = to.Time, to.Start.Microseconds()
	}
	numbers = append(numbers, keys.begin(options.From)...)
	numbers = append(numbers,
		from.Time, from.Position, keys.twice(from.Time), soundFrom, toTime, soundTo,
		int64(options.From)*fragmentsEach+1)
	return newPartRecords(wire.JobSegment, tracks, numbers), nil
}

// twice returns 1 if more than one key frame has this time, which a damaged file can have.
func (k *KeyFrames) twice(time int64) int64 {
	count := 0
	for _, frame := range k.Frames {
		if frame.Time == time {
			count++
		}
	}
	return int64(min(count, 2) - 1)
}

// begin returns where to start reading for a segment from a key frame: an earlier one,
// because sound can be stored before its picture. Exactly soundLead is not enough, because
// the sound can also be in front of that key frame. Without one, that is the start of the
// file. The same goes for a part without sound: if the index of a file is a bit wrong, the
// module would miss pictures from the key frame itself.
func (k *KeyFrames) begin(from int) []int64 {
	for i := from - 1; i >= 0; i-- {
		frame := k.Frames[i]
		if frame.Position >= 0 && frame.Start < k.Frames[from].Start-soundLead {
			return []int64{frame.Time, frame.Position, frame.Fragment}
		}
	}
	return []int64{wire.NotSet, wire.NotSet, wire.NotSet}
}
