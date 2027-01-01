package mediabox

import (
	"context"
	"errors"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

// KeyFrameOptions are the options of Engine.KeyFrames.
type KeyFrameOptions struct {
	// Limits are those of DefaultKeyFrameLimits for the size of the file where they
	// are zero.
	Limits Limits
	// Stream is the number of the film. If it is nil, it is the one that FFmpeg finds
	// best, which is not a cover.
	Stream *int
}

// KeyFrames are the places of a film where decoding can start.
type KeyFrames struct {
	// Stream is the number of the film.
	Stream int
	// FromIndex means that some of them came from the index of the file. Only the last
	// one of these was looked up in the file, or none if the header of an MP4 file has
	// all of them. Without it, the list has the key frames of Packets, and can have more
	// if something is wrong with the sound, see docs/key-frames.md.
	FromIndex bool
	// Frames are in the order in which the film is decoded. Their times can go back,
	// because the clock of a recording can start again.
	Frames []KeyFrame
}

// KeyFrame is one key frame of a film.
type KeyFrame struct {
	// Start is its time after the start of the file, which is Facts.Start. In MP4 and
	// AVI it is when the picture is decoded, which can be slightly before 0, and in
	// others when it is shown.
	Start time.Duration
	// Time is the same as the file counts it, in units of the time base of the stream.
	Time int64
	// Position is where the file has to be read to find it again, or -1 if that is not
	// known. In Matroska, that is the cluster with the picture, or an earlier one if the
	// file is damaged.
	Position int64
	// Fragment is where the fragment with the key frame begins in an MP4 file, or -1 if
	// it is in none.
	Fragment int64
}

// KeyFrames lists the key frames of a film. If the file has an index, that needs a few
// requests, and the module reads the end of the film to find those that the index lacks.
// If it has none, or one that stops early, is damaged or is found to be wrong, the
// module reads up to the whole file. docs/key-frames.md says what an index can hide.
//
// The error is an *Error, unless an argument is wrong. If a limit or a deadline ended
// the run, or the file is damaged or cut off, the key frames so far are returned
// together with the error. They are nil if the run ended before the module had compared
// the index with the file, and for any other error. Frames can be missing at the end of
// the list as they can with Packets. The Report is always set.
//
// No error does not mean that the file is whole, because the end of the film can be
// missing without a trace in its index, and an index can be wrong without a sign of it.
func (e *Engine) KeyFrames(ctx context.Context, source Source, options KeyFrameOptions) (*KeyFrames, Report, error) {
	if s := options.Stream; s != nil && (*s < 0 || *s >= wire.MaxStreams) {
		return nil, e.report(options.Limits), errors.New("mediabox: KeyFrameOptions.Stream is not the number of a stream")
	}
	records := newKeyFrameRecords(options.Stream, source.Size)
	report, err := e.do(ctx, source, options.Limits, DefaultKeyFrameLimits(source.Size), records)
	if err != nil && !keepsList(report.Reason) {
		return nil, report, err
	}
	return records.keyFrames, report, err
}
