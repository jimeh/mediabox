// Package wire has the frames that mediabox and its native program exchange over
// pipes, and the numbers of the records that the module writes. All numbers are
// little-endian.
package wire

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"time"
)

// Version is the version of the protocol, which both sides must share.
const Version = 4

// Limits of the protocol.
const (
	// PageSize is the unit in which the memory of a module grows.
	PageSize = 64 << 10
	// MaxPages is the largest memory of the module, 1 GiB.
	MaxPages = 16384
	// MaxRead is the largest part of the file that one request asks for.
	MaxRead = 256 << 10
	// MaxRecord is the largest record or warning.
	MaxRecord = 64 << 10
	// HeaderSize is the size of a frame without its payload.
	HeaderSize = 5
	// PacketSize is the size of one packet in a RecordPackets.
	PacketSize = 48
	// TimeBaseSize is the size of a RecordTimeBase.
	TimeBaseSize = 12
	// CodecHeaderHead is the size of what is in front of the bytes in a
	// RecordCodecHeader: the number of the stream and the size of its whole header.
	CodecHeaderHead = 8
	// KeyFramesFromSize is the size of a RecordKeyFramesFrom: the number of the
	// stream, and 1 if key frames came from the index of the file, else 0.
	KeyFramesFromSize = 8
	// KeyFrameSize is the size of one key frame in a RecordKeyFrames: its time in
	// microseconds after the start of the file, its time in units of the stream, its
	// position in the file or -1, and the place of its fragment in an MP4 file or -1.
	KeyFrameSize = 32
	// PartStreamSize is the size of the number of one stream in a RecordPart. The first
	// one is the film, also if the part does not have it, and the others are the sound in
	// the order of their numbers.
	PartStreamSize = 4
	// PartEndSize is the size of a RecordPartEnd: how many packets were refused, 1 if
	// reading failed before the end of the part, else 0, and where the film starts in
	// microseconds, which is at most MaxLead before 0.
	PartEndSize = 20
	// MaxLead is how much later the times of a track can be in a part.
	MaxLead = time.Minute
	// MaxParameters is the largest number of parameters of a job.
	MaxParameters = 32

	// The largest numbers of streams, chapters and tags of a file, and the
	// largest sizes of a tag in bytes.
	MaxStreams  = 256
	MaxChapters = 4096
	MaxTags     = 4096
	MaxTagKey   = 128
	MaxTagValue = 4096
	// MaxStreamsFound is where FFmpeg stops, so no more than what is above MaxStreams
	// can be left out.
	MaxStreamsFound = 1000

	// The largest header of a codec that is returned, and the largest size of all
	// that are returned for a file.
	MaxCodecHeader  = 256 << 10
	MaxCodecHeaders = 2 << 20

	// MaxDispositions is the largest number of dispositions of a stream. FFmpeg
	// keeps them in the bits of a positive number.
	MaxDispositions = 31

	maxFFmpeg    = 32
	minHelloSize = 40
	startSize    = 40 // without parameters
	parameter    = 8
	readSize     = 12
	endSize      = 12
)

// Kind is the first byte of a frame.
type Kind uint8

// The host sends Start and Data, the program sends the others.
const (
	KindStart  Kind = 'S'
	KindData   Kind = 'D'
	KindHello  Kind = 'H'
	KindRead   Kind = 'R'
	KindRecord Kind = 'O'
	KindWarn   Kind = 'W'
	KindEnd    Kind = 'E'
)

// RecordKind says what a record describes.
type RecordKind uint8

// The first six and RecordCodecs are objects of JSON, and the others are binary. RecordTimeBase,
// RecordKeyFramesFrom, RecordPartEnd, and each packet, key frame or stream in
// RecordPackets, RecordKeyFrames and RecordPart have fixed sizes. RecordCodecHeader
// has a head and then a part of the header, or nothing if there is none or if it is
// left out. RecordMedia has the next bytes of MP4, between RecordPart and RecordPartEnd.
// RecordCodecs is there too, once for a header, with the name of each codec in it.
const (
	RecordFile RecordKind = iota + 1
	RecordStream
	RecordChapter
	RecordFileTags
	RecordStreamTags
	RecordChapterTags
	RecordTimeBase
	RecordPackets
	RecordCodecHeader
	RecordKeyFramesFrom
	RecordKeyFrames
	RecordPart
	RecordMedia
	RecordPartEnd
	RecordCodecs
)

// Job is what the module shall do.
type Job uint8

const (
	// JobCheck only starts the program.
	JobCheck Job = iota
	JobProbe
	JobPackets
	// JobKeyFrames has one parameter, the number of the film or NotSet.
	JobKeyFrames
	// JobHeader has the number of the film or NotSet, SoundSets numbers with one
	// bit for each stream whose sound is wanted, the lowest for stream 0, and 1 if the
	// film shall not be in the result, else 0.
	JobHeader
	// JobSegment has the same and then, where NotSet is none:
	//   - the time, position and fragment of the key frame where reading starts,
	//   - the time and position of the key frame at the start, 1 if the list has that
	//     time more than once and else 0, and the time in microseconds from which
	//     there is sound,
	//   - the time of the key frame behind the segment, and the time in microseconds
	//     up to which there is sound, and
	//   - the number of the first fragment.
	JobSegment
)

// SoundSets is how many numbers have a bit for each stream.
const SoundSets = MaxStreams / 64

// NotSet is the value of a parameter that the caller did not set.
const NotSet = math.MinInt64

// These flags ask a JobProbe for more than the facts.
const (
	FlagTags = 1 << iota
	FlagCodecHeaders
)

// ErrInvalid means that the other side broke the protocol.
var ErrInvalid = errors.New("the frame is not valid")

// Header is the start of a frame.
type Header struct {
	Kind Kind
	Size int
}

// ReadHeader reads the start of a frame. It returns ErrInvalid for an unknown
// kind and for a size that the kind cannot have, so that the caller can allocate
// Size bytes. It returns io.EOF only if there is no further frame.
func ReadHeader(r io.Reader) (Header, error) {
	var b [HeaderSize]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return Header{}, err
	}
	kind, size := Kind(b[0]), binary.LittleEndian.Uint32(b[1:])
	var least, most uint32
	switch kind {
	case KindStart:
		least, most = startSize, startSize+MaxParameters*parameter
	case KindData:
		least, most = 0, MaxRead
	case KindHello:
		least, most = minHelloSize, minHelloSize+maxFFmpeg
	case KindRead:
		least, most = readSize, readSize
	case KindRecord, KindWarn:
		least, most = 1, 1+MaxRecord
	case KindEnd:
		least, most = endSize, endSize
	default:
		return Header{}, ErrInvalid
	}
	if size < least || size > most || kind == KindStart && (size-startSize)%parameter != 0 {
		return Header{}, ErrInvalid
	}
	return Header{Kind: kind, Size: int(size)}, nil
}

// WriteFrame writes a whole frame.
func WriteFrame(w io.Writer, kind Kind, payload []byte) error {
	b := [HeaderSize]byte{byte(kind)}
	binary.LittleEndian.PutUint32(b[1:], uint32(len(payload)))
	if _, err := w.Write(b[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// Start is the first frame. It tells the program its job.
type Start struct {
	Version  uint16
	Job      Job
	Flags    uint8
	MaxPages uint32
	Size     int64
	// Extension has up to 8 characters, the first in the lowest byte.
	Extension uint64
	ReadBytes int64
	Requests  int64
	// Parameters are up to MaxParameters numbers, whose meaning depends on the Job.
	Parameters []int64
}

// Encode returns the payload of the frame.
func (s Start) Encode() []byte {
	b := make([]byte, 0, startSize+len(s.Parameters)*parameter)
	b = binary.LittleEndian.AppendUint16(b, s.Version)
	b = append(b, byte(s.Job), s.Flags)
	b = binary.LittleEndian.AppendUint32(b, s.MaxPages)
	b = binary.LittleEndian.AppendUint64(b, uint64(s.Size))
	b = binary.LittleEndian.AppendUint64(b, s.Extension)
	b = binary.LittleEndian.AppendUint64(b, uint64(s.ReadBytes))
	b = binary.LittleEndian.AppendUint64(b, uint64(s.Requests))
	for _, p := range s.Parameters {
		b = binary.LittleEndian.AppendUint64(b, uint64(p))
	}
	return b
}

// DecodeStart reads the payload of a KindStart.
func DecodeStart(b []byte) (Start, error) {
	if len(b) < startSize || len(b) > startSize+MaxParameters*parameter || (len(b)-startSize)%parameter != 0 {
		return Start{}, ErrInvalid
	}
	s := Start{
		Version:   binary.LittleEndian.Uint16(b),
		Job:       Job(b[2]),
		Flags:     b[3],
		MaxPages:  binary.LittleEndian.Uint32(b[4:]),
		Size:      int64(binary.LittleEndian.Uint64(b[8:])),
		Extension: binary.LittleEndian.Uint64(b[16:]),
		ReadBytes: int64(binary.LittleEndian.Uint64(b[24:])),
		Requests:  int64(binary.LittleEndian.Uint64(b[32:])),
	}
	for b := range slices.Chunk(b[startSize:], parameter) {
		s.Parameters = append(s.Parameters, int64(binary.LittleEndian.Uint64(b)))
	}
	return s, nil
}

// Status says if the program can do its job.
type Status uint8

const (
	StatusReady Status = iota
	// StatusNoAddressSpace means that the system does not let the program reserve
	// the addresses that it needs.
	StatusNoAddressSpace
	// StatusLimitTooLow means that MaxPages is less than the module starts with.
	StatusLimitTooLow
	// StatusOther is any other reason.
	StatusOther
)

// Hello is the first frame of the program.
type Hello struct {
	Version      uint16
	Status       Status
	InitialPages uint32
	Module       [32]byte
	FFmpeg       string
}

// Encode returns the payload of the frame.
func (h Hello) Encode() []byte {
	b := make([]byte, 0, minHelloSize+len(h.FFmpeg))
	b = binary.LittleEndian.AppendUint16(b, h.Version)
	b = append(b, byte(h.Status), 0)
	b = binary.LittleEndian.AppendUint32(b, h.InitialPages)
	b = append(b, h.Module[:]...)
	return append(b, h.FFmpeg...)
}

// DecodeHello reads the payload of a KindHello. For another version it returns
// only that, because the rest may have changed.
func DecodeHello(b []byte) (Hello, error) {
	if len(b) < minHelloSize || len(b) > minHelloSize+maxFFmpeg {
		return Hello{}, ErrInvalid
	}
	h := Hello{Version: binary.LittleEndian.Uint16(b)}
	if h.Version != Version {
		return h, nil
	}
	h.Status = Status(b[2])
	h.InitialPages = binary.LittleEndian.Uint32(b[4:])
	h.Module = [32]byte(b[8:40])
	if h.Status > StatusOther || b[3] != 0 || h.InitialPages > MaxPages {
		return Hello{}, ErrInvalid
	}
	for _, c := range b[minHelloSize:] {
		if c < ' ' || c > '~' {
			return Hello{}, ErrInvalid
		}
	}
	h.FFmpeg = string(b[minHelloSize:])
	return h, nil
}

// Read asks for a part of the file.
type Read struct {
	Offset int64
	Length uint32
}

// Encode returns the payload of the frame.
func (r Read) Encode() []byte {
	b := binary.LittleEndian.AppendUint64(make([]byte, 0, readSize), uint64(r.Offset))
	return binary.LittleEndian.AppendUint32(b, r.Length)
}

// DecodeRead reads the payload of a KindRead.
func DecodeRead(b []byte) (Read, error) {
	if len(b) != readSize {
		return Read{}, ErrInvalid
	}
	return Read{
		Offset: int64(binary.LittleEndian.Uint64(b)),
		Length: binary.LittleEndian.Uint32(b[8:]),
	}, nil
}

// Trap says how the module was stopped by its own fault.
type Trap uint8

// The faults are an access outside of the memory, too many calls inside each
// other, and any other.
const (
	TrapNone Trap = iota
	TrapMemory
	TrapDepth
	TrapOther
)

// End is the last frame of the program.
type End struct {
	Trap          Trap
	GrowthRefused bool
	// Code is 0 or a negative error code of FFmpeg.
	Code      int32
	PeakPages uint32
}

// Encode returns the payload of the frame.
func (e End) Encode() []byte {
	b := append(make([]byte, 0, endSize), byte(e.Trap), 0, 0, 0)
	if e.GrowthRefused {
		b[1] = 1
	}
	b = binary.LittleEndian.AppendUint32(b, uint32(e.Code))
	return binary.LittleEndian.AppendUint32(b, e.PeakPages)
}

// DecodeEnd reads the payload of a KindEnd.
func DecodeEnd(b []byte) (End, error) {
	if len(b) != endSize {
		return End{}, ErrInvalid
	}
	e := End{
		Trap:          Trap(b[0]),
		GrowthRefused: b[1] == 1,
		Code:          int32(binary.LittleEndian.Uint32(b[4:])),
		PeakPages:     binary.LittleEndian.Uint32(b[8:]),
	}
	if e.Trap > TrapOther || b[1] > 1 || b[2] != 0 || b[3] != 0 || e.Trap != TrapNone && e.Code != 0 {
		return End{}, ErrInvalid
	}
	return e, nil
}
