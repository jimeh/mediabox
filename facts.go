package mediabox

import (
	"math"
	"time"
)

// Probe is what Engine.Probe found.
type Probe struct {
	// Facts are technical, and have no text that a person wrote.
	Facts Facts
	// Tags is nil unless ProbeOptions.Tags asked for them.
	Tags *Tags
	// CodecHeaders is nil unless ProbeOptions.CodecHeaders asked for them. It has
	// one for each of Facts.Streams, in the same order.
	CodecHeaders []CodecHeader
}

// Facts describes a file. Names of formats, codecs and the like are those of
// FFmpeg. A field that is not known has the value that its comment names.
//
// Times are relative to the start of the file, unless their comment says
// otherwise. Start is where that is.
type Facts struct {
	// Format is FFmpeg's name of the container, such as "matroska,webm".
	Format string
	// Start is the first time in the file as the file itself counts, which is
	// often not zero in recordings. It is nil if it is not known. Then the other
	// times count from zero.
	Start *time.Duration
	// Duration is how long the file plays, or nil if it is not known.
	Duration *time.Duration
	// DurationFrom says where Duration comes from. It is empty if that is not
	// known.
	DurationFrom DurationSource
	// BitRate is in bits per second, or 0 if it is not known.
	BitRate int64
	// ReadToEnd says that every packet of the file was looked at, from the start
	// to the end. Then a video without a size or without a key frame really has
	// none. Otherwise, one may come later in the file.
	ReadToEnd bool
	// Streams are in the order of FFmpeg, so that Streams[i].Index is i. There are
	// at most 256.
	Streams []Stream
	// StreamsLeftOut is how many streams FFmpeg found beyond the 256 in Streams, or
	// 0. FFmpeg stops at 1000 in all, so 744 can mean that the file has even more. In
	// some containers a stream only shows up with its first packet, and one that
	// comes after the part that was read is neither here nor in Streams.
	StreamsLeftOut int
	// Chapters are in the order of the file.
	Chapters []Chapter
}

// DurationSource says where the duration of a file comes from.
type DurationSource string

const (
	// DurationFromContainer is what the file says about itself.
	DurationFromContainer DurationSource = "container"
	// DurationFromIndex was computed from the last part that an index names.
	DurationFromIndex DurationSource = "index"
	// DurationFromTail was computed from the last part, which was found by
	// searching back from the end.
	DurationFromTail DurationSource = "tail"
	// DurationFromEstimate is only a guess from the bit rate and the size.
	DurationFromEstimate DurationSource = "estimate"
)

// StreamKind is the kind of a stream.
type StreamKind string

// These are all kinds. The pictures of a video and a single cover are both
// KindVideo.
const (
	KindVideo      StreamKind = "video"
	KindAudio      StreamKind = "audio"
	KindSubtitle   StreamKind = "subtitle"
	KindData       StreamKind = "data"
	KindAttachment StreamKind = "attachment"
	// KindUnknown is a stream that FFmpeg does not know.
	KindUnknown StreamKind = "unknown"
)

// Stream describes one stream, such as a sound track.
type Stream struct {
	// Index is the number of the stream, from 0.
	Index int
	// Kind says which of Video and Audio is set.
	Kind StreamKind
	// Codec is FFmpeg's name, or empty if it is not known.
	Codec string
	// Profile is FFmpeg's name, or empty if it is not known.
	Profile string
	// Level is the number that the codec uses, such as 41 for level 4.1 of H.264.
	// It is nil if it is not known.
	Level *int
	// TimeBase is the unit of the times of its packets, in seconds. Its Den is 0
	// if it is not known.
	TimeBase Rational
	// Start is when the stream starts, or nil if it is not known.
	Start *time.Duration
	// Duration is what the container says about this stream alone, or nil if it is
	// not known.
	Duration *time.Duration
	// End is the end of what the stream shows or plays, or nil if it is not known.
	// The picture can end long before the file does.
	End *time.Duration
	// BitRate is in bits per second, or 0 if it is not known.
	BitRate int64
	// Dispositions are FFmpeg's names, such as "default" or "attached_pic".
	Dispositions []string
	// Language is a code such as "eng" as the file has it, or empty if it has none
	// or something that is no code. It has only letters, digits and "-", at most
	// 16.
	Language string
	// Video is set for KindVideo and nil for every other kind.
	Video *Video
	// Audio is set for KindAudio and nil for every other kind.
	Audio *Audio
}

// Video describes a stream of pictures. Text that is not known is empty.
type Video struct {
	// Width and Height are in pixels, or 0 if they are not known.
	Width, Height int
	// SampleAspectRatio is the shape of a pixel. Its Den is 0 if it is not known.
	SampleAspectRatio Rational
	// FrameRate is in pictures per second. Its Den is 0 if it is not known.
	FrameRate Rational
	// PixelFormat is FFmpeg's name, such as "yuv420p10le".
	PixelFormat string
	// Depth is the number of bits of each colour of a pixel, or 0 if it is not
	// known.
	Depth int
	// FieldOrder is "progressive", or for interlaced video "tt", "bb", "tb" or
	// "bt". The first letter is the field that is stored first and the second the
	// field that is shown first, top or bottom.
	FieldOrder string
	// Rotation is by how many degrees a player has to turn the picture against the
	// clock, from 0 to 359. It is 0 if the file does not ask for that.
	Rotation int
	// Range is "tv" or "pc", which are limited and full range.
	Range string
	// Primaries is FFmpeg's name of the colour primaries, such as "bt2020".
	Primaries string
	// Transfer is FFmpeg's name of the transfer function, such as "smpte2084".
	Transfer string
	// Matrix is FFmpeg's name of the colour matrix, such as "bt2020nc".
	Matrix string
	// Mastering is nil if the file does not describe the display.
	Mastering *Mastering
	// Light is nil if the file does not describe the light.
	Light *Light
	// HDR10Plus says that the pictures have metadata of HDR10+.
	HDR10Plus bool
	// DolbyVision is nil if the file has none.
	DolbyVision *DolbyVision
	// KeyFrame says that a key frame was seen. See Facts.ReadToEnd for what it
	// means if there was none.
	KeyFrame bool
}

// Mastering describes the display on which a video was made. The Den of a value
// is 0 if it is not known.
type Mastering struct {
	// The primary colours of the display, and its white.
	Red, Green, Blue, White Chromaticity
	// Min and Max are the luminance in candela per square metre.
	Min, Max Rational
}

// Chromaticity is a colour in the CIE 1931 diagram.
type Chromaticity struct{ X, Y Rational }

// Light describes how bright the pictures of a video are, in candela per square
// metre. A value is 0 if it is not known.
type Light struct {
	// MaxCLL is the brightest pixel.
	MaxCLL int
	// MaxFALL is the largest average of a picture.
	MaxFALL int
}

// DolbyVision is the configuration of Dolby Vision.
type DolbyVision struct {
	// Profile is a number such as 5, 7 or 8.
	Profile int
	// Level stands for the largest size and frame rate.
	Level int
	// Compatibility says what other players can show: 0 nothing, 1 HDR10, 2 SDR, 4
	// HLG.
	Compatibility int
	// RPU, EL and BL say if the metadata, the enhancement layer and the base layer
	// are there.
	RPU, EL, BL bool
}

// Audio describes a stream of sound.
type Audio struct {
	// SampleRate is in samples per second, or 0 if it is not known.
	SampleRate int
	// Channels is 0 if it is not known.
	Channels int
	// Layout says which channels these are. It is FFmpeg's name, such as
	// "5.1(side)", or its list of the channels if the layout has no name, such as
	// "4 channels (FL+FR+LFE+BC)". For ambisonic sound in its usual order it is such
	// as "ambisonic 1" or "ambisonic 1+stereo". It is empty if it is not known, also
	// if only the number of channels is, and if the text would have more than 96
	// characters.
	Layout string
	// Depth is the number of bits of a sample before it was compressed, or 0 if it
	// is not known, as for codecs that do not keep it.
	Depth int
}

// Chapter is a part of the file. Its title is in Tags.
type Chapter struct {
	// Start and End are nil if they are not known.
	Start, End *time.Duration
}

// Rational is an exact fraction. A Den of 0 means that the value is not known.
type Rational struct{ Num, Den int32 }

// Float returns the value, or 0 if it is not known.
func (r Rational) Float() float64 {
	if r.Den == 0 {
		return 0
	}
	return float64(r.Num) / float64(r.Den)
}

// Tags is what people wrote into the file, such as titles. The text is valid
// UTF-8, but can have any character.
type Tags struct {
	// File has the tags of the whole file.
	File []Tag
	// Streams has the tags of each stream of Facts.Streams.
	Streams [][]Tag
	// Chapters has the tags of each chapter of Facts.Chapters.
	Chapters [][]Tag
}

// Tag is one name and its text, such as "title". A name can come more than once.
type Tag struct{ Key, Value string }

// CodecHeader is what a decoder needs to know before the first packet of a stream,
// such as the content of the avcC box in MP4 or the CodecPrivate in Matroska. It is
// what FFmpeg calls extradata, at the moment when it has read the header of the
// file. That is not always what the file has, and docs/probing.md has examples.
//
// If Size is 0, FFmpeg has no header. The file may still have one, such as for VP9,
// where FFmpeg drops it. If Size is not 0 but Data is nil, the header was
// left out, because it has more than 256 KiB or did not fit into the 2 MiB for all
// streams together.
//
// The bytes are untrusted, and nothing in them was checked. They can hold text,
// such as a title or the notes of an encoder. For a stream of KindAttachment they
// are the whole attached file.
type CodecHeader struct {
	// Size is the real size in bytes, also if the header was left out.
	Size int
	// Data has exactly Size bytes, or is nil. A header is never cut.
	Data []byte
}

// Packets is the structure of a file.
type Packets struct {
	// TimeBases has the unit of the times of each stream in seconds, by the number
	// of the stream. The Den is 0 for a stream without packets.
	TimeBases []Rational
	// Packets are in the order of the file.
	Packets []Packet
}

// UnknownTicks is a time in a Packet that is not known.
const UnknownTicks = math.MinInt64

// Packet describes one packet of a stream, such as one compressed picture. Its
// times are in units of the stream's time base, as the file counts. They are
// UnknownTicks if they are not known.
type Packet struct {
	// Stream is the number of the stream, from 0.
	Stream int
	Flags  PacketFlags
	// PTS is when the packet is shown or played.
	PTS int64
	// DTS is when the packet has to be decoded.
	DTS int64
	// Duration is how long it is shown or played.
	Duration int64
	// Position is where the packet is in the file, or -1 if it is not known.
	Position int64
	// Size is in bytes, after a compression by the container was undone.
	Size int64
}

// PacketFlags are properties of a packet.
type PacketFlags uint32

const (
	// PacketKey means that decoding can start here.
	PacketKey PacketFlags = 1
	// PacketCorrupt means that FFmpeg knows that the packet is damaged.
	PacketCorrupt PacketFlags = 2
	// PacketDiscard means that the packet is decoded but not shown or played.
	PacketDiscard PacketFlags = 4
	// PacketDisposable means that no other packet needs this one.
	PacketDisposable PacketFlags = 16
)
