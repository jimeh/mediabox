package mediabox

import (
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jimeh/mediabox/internal/wire"
)

var (
	technical = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._,:+()/-]{0,95}$`)
	language  = regexp.MustCompile(`^[A-Za-z0-9-]{1,16}$`)
	// The names of the codecs of a film and of sound that the module can give, and behind a
	// space what supplements one. Nothing in them is free text.
	filmCodec = regexp.MustCompile(`^(` +
		`avc1\.[0-9a-f]{6}|` +
		`hvc1\.[ABC]?[0-9]{1,2}\.[0-9A-F]{1,8}\.[LH][0-9]{1,3}(\.[0-9A-F]{1,2}){0,6}( dvh1\.08\.` + dolbyLevel + `/db(1p|2g|4h))?|` +
		`dvh1\.05\.` + dolbyLevel + `|` +
		`av01\.[0-7]\.[0-9]{2}[MH]\.(08|10|12)(\.[01]\.[01]{2}[0-3](\.[0-9]{2,3}){3}\.[01])?( dav1\.10\.` + dolbyLevel + `/db(1p|2g|4h))?|` +
		`vp09(\.[0-9]{2}){3})$`)
	soundCodec = regexp.MustCompile(`^(mp4a\.40\.[1-9][0-9]?|mp4a\.6[9B]|ac-3|ec-3|Opus|fLaC)$`)
)

const dolbyLevel = `(0[1-9]|1[0-3])`

// These errors end up in the text of an *Error, so none has anything from the
// record.
var (
	errKind    = errors.New("a record of the wrong kind for this job")
	errOrder   = errors.New("a record in the wrong order")
	errCount   = errors.New("too many records, or fewer than announced")
	errContent = errors.New("a record with a value that is not allowed")
)

// records checks the records of a job and builds its result. What it has built is
// valid after every record, but only complete after complete.
type records struct {
	job      wire.Job
	flags    uint8
	started  bool // there was a file record
	streams  int  // as announced
	chapters int
	origin   int64 // the start of the file in microseconds
	facts    Facts
	tags     *Tags // nil if nobody asked for them
	tagCount int
	packets  Packets

	codecHeaders []CodecHeader // nil if nobody asked for them
	headerBytes  int           // of all codec headers that are not left out
	missing      int           // of the last codec header

	parameters []int64    // of the job, for the module
	size       int64      // of the file
	keyFrames  *KeyFrames // nil until the module said where they come from

	writer io.Writer // of the caller, for a part
	wanted Tracks    // that a part may have
	part   *Part     // nil until the module said which tracks it has
	boxes  boxes     // of the part
	filled bool      // the part has media
	ended  bool      // the part is complete
}

// newRecords takes the flags that the module gets for the job.
func newRecords(job wire.Job, flags uint8) *records {
	r := &records{job: job, flags: flags}
	if flags&wire.FlagTags != 0 {
		r.tags = &Tags{}
	}
	if flags&wire.FlagCodecHeaders != 0 {
		r.codecHeaders = []CodecHeader{}
	}
	return r
}

// newKeyFrameRecords takes the film to look at, or nil for any, and the size of the
// file.
func newKeyFrameRecords(stream *int, size int64) *records {
	r := newRecords(wire.JobKeyFrames, 0)
	r.size = size
	r.parameters = []int64{wire.NotSet}
	if stream != nil {
		r.parameters[0] = int64(*stream)
	}
	return r
}

// jobOf returns the job that has records of a kind.
func jobOf(kind wire.RecordKind) wire.Job {
	switch kind {
	case wire.RecordTimeBase, wire.RecordPackets:
		return wire.JobPackets
	case wire.RecordKeyFramesFrom, wire.RecordKeyFrames:
		return wire.JobKeyFrames
	case wire.RecordPart, wire.RecordMedia, wire.RecordPartEnd:
		return wire.JobSegment
	case wire.RecordCodecs:
		return wire.JobHeader
	case wire.RecordFile, wire.RecordStream, wire.RecordChapter, wire.RecordFileTags,
		wire.RecordStreamTags, wire.RecordChapterTags, wire.RecordCodecHeader:
	}
	return wire.JobProbe
}

// add takes the next record.
func (r *records) add(kind wire.RecordKind, data []byte) error {
	job := jobOf(kind)
	if r.job != job && (r.job != wire.JobHeader || job != wire.JobSegment) {
		return errKind
	}
	// The file record ends the codec headers, and comes before everything else.
	if job == wire.JobProbe && r.started == (kind == wire.RecordFile || kind == wire.RecordCodecHeader) {
		return errOrder
	}
	switch kind {
	case wire.RecordFile:
		return r.addFile(data)
	case wire.RecordStream:
		return r.addStream(data)
	case wire.RecordChapter:
		return r.addChapter(data)
	case wire.RecordFileTags, wire.RecordStreamTags, wire.RecordChapterTags:
		return r.addTags(kind, data)
	case wire.RecordTimeBase:
		return r.addTimeBase(data)
	case wire.RecordPackets:
		return r.addPackets(data)
	case wire.RecordCodecHeader:
		return r.addCodecHeader(data)
	case wire.RecordKeyFramesFrom:
		return r.addKeyFramesFrom(data)
	case wire.RecordKeyFrames:
		return r.addKeyFrames(data)
	case wire.RecordPart:
		return r.addPart(data)
	case wire.RecordMedia:
		return r.addMedia(data)
	case wire.RecordPartEnd:
		return r.addPartEnd(data)
	case wire.RecordCodecs:
		return r.addCodecs(data)
	}
	return errKind
}

// complete says if the module may end here.
func (r *records) complete() error {
	switch r.job {
	case wire.JobCheck, wire.JobPackets:
		return nil
	case wire.JobKeyFrames:
		if r.keyFrames == nil {
			return errOrder
		}
		return nil
	case wire.JobHeader, wire.JobSegment:
		if !r.ended {
			return errOrder
		}
		return nil
	case wire.JobProbe:
	}
	if !r.started {
		return errOrder
	}
	if len(r.facts.Streams) != r.streams || len(r.facts.Chapters) != r.chapters {
		return errCount
	}
	return nil
}

// decode reads an object of JSON. It refuses unknown and repeated names and text
// that is not UTF-8.
func decode(data []byte, to any) error {
	if json.Unmarshal(data, to, json.RejectUnknownMembers(true)) != nil {
		return errContent
	}
	return nil
}

type fileRecord struct {
	Format         string         `json:"format"`
	Start          *int64         `json:"start_us"`
	Duration       *int64         `json:"duration_us"`
	DurationFrom   DurationSource `json:"duration_from"`
	BitRate        int64          `json:"bit_rate"`
	ReadToEnd      bool           `json:"read_to_end"`
	Streams        int            `json:"streams"`
	StreamsLeftOut int            `json:"streams_left_out"`
	Chapters       int            `json:"chapters"`
}

func (r *records) addFile(data []byte) error {
	var f fileRecord
	if err := decode(data, &f); err != nil {
		return err
	}
	switch f.DurationFrom {
	case "", DurationFromContainer, DurationFromIndex, DurationFromTail, DurationFromEstimate:
	default:
		return errContent
	}
	if !technical.MatchString(f.Format) || min(f.BitRate, int64(f.Streams), int64(f.StreamsLeftOut), int64(f.Chapters)) < 0 {
		return errContent
	}
	if f.Streams > wire.MaxStreams || f.Chapters > wire.MaxChapters {
		return errCount
	}
	// The module only leaves out streams that are too many.
	if f.StreamsLeftOut > 0 && f.Streams != wire.MaxStreams ||
		f.StreamsLeftOut > wire.MaxStreamsFound-wire.MaxStreams {
		return errCount
	}
	if r.codecHeaders != nil && (len(r.codecHeaders) != f.Streams || r.missing > 0) {
		return errCount
	}
	r.started, r.streams, r.chapters = true, f.Streams, f.Chapters
	r.facts = Facts{
		Format:         f.Format,
		Start:          moment(f.Start, 0),
		Duration:       length(f.Duration),
		DurationFrom:   f.DurationFrom,
		BitRate:        f.BitRate,
		ReadToEnd:      f.ReadToEnd,
		StreamsLeftOut: f.StreamsLeftOut,
	}
	if r.facts.Start != nil {
		r.origin = *f.Start
	}
	return nil
}

// moment turns microseconds into a time after origin. A damaged file can have a
// time that no Duration can hold, and that is unknown then.
func moment(us *int64, origin int64) *time.Duration {
	const most = math.MaxInt64 / int64(time.Microsecond) / 2
	if us == nil || *us < -most || *us > most {
		return nil
	}
	d := time.Duration(*us-origin) * time.Microsecond
	return &d
}

// length is a moment that cannot be negative.
func length(us *int64) *time.Duration {
	if us != nil && *us < 0 {
		return nil
	}
	return moment(us, 0)
}

// rational is a pair of numbers. Its Den is 0 if it was left out.
type rational [2]int32

func (q *rational) value() Rational {
	if q == nil {
		return Rational{}
	}
	return Rational{Num: q[0], Den: q[1]}
}

func (q *rational) valid() bool { return q == nil || q[0] >= 0 && q[1] > 0 }

// positive returns a value for which zero means unknown.
func (q *rational) positive() Rational {
	if q == nil || q[0] == 0 {
		return Rational{}
	}
	return q.value()
}

type streamRecord struct {
	Index        *int         `json:"index"`
	Kind         StreamKind   `json:"kind"`
	Codec        string       `json:"codec"`
	Profile      string       `json:"profile"`
	Level        *int32       `json:"level"`
	TimeBase     *rational    `json:"time_base"`
	Start        *int64       `json:"start_us"`
	Duration     *int64       `json:"duration_us"`
	End          *int64       `json:"end_us"`
	BitRate      int64        `json:"bit_rate"`
	Dispositions []string     `json:"dispositions"`
	Language     *string      `json:"language"`
	Video        *videoRecord `json:"video"`
	Audio        *audioRecord `json:"audio"`
}

type videoRecord struct {
	Width       int32            `json:"width"`
	Height      int32            `json:"height"`
	SAR         *rational        `json:"sar"`
	FrameRate   *rational        `json:"frame_rate"`
	PixelFormat string           `json:"pixel_format"`
	Depth       int32            `json:"depth"`
	FieldOrder  string           `json:"field_order"`
	Rotation    int32            `json:"rotation"`
	Range       string           `json:"range"`
	Primaries   string           `json:"primaries"`
	Transfer    string           `json:"transfer"`
	Matrix      string           `json:"matrix"`
	Mastering   *masteringRecord `json:"mastering"`
	Light       *lightRecord     `json:"light"`
	HDR10Plus   bool             `json:"hdr10_plus"`
	DolbyVision *dolbyRecord     `json:"dolby_vision"`
	KeyFrame    bool             `json:"key_frame"`
}

type masteringRecord struct {
	Primaries *[6]rational `json:"primaries"`
	White     *[2]rational `json:"white"`
	Min       *rational    `json:"min"`
	Max       *rational    `json:"max"`
}

type lightRecord struct {
	MaxCLL  int32 `json:"max_cll"`
	MaxFALL int32 `json:"max_fall"`
}

type dolbyRecord struct {
	Profile       int32 `json:"profile"`
	Level         int32 `json:"level"`
	Compatibility int32 `json:"compatibility"`
	RPU           bool  `json:"rpu"`
	EL            bool  `json:"el"`
	BL            bool  `json:"bl"`
}

type audioRecord struct {
	SampleRate int32  `json:"sample_rate"`
	Channels   int32  `json:"channels"`
	Layout     string `json:"layout"`
	Depth      int32  `json:"depth"`
}

func (r *records) addStream(data []byte) error {
	var s streamRecord
	if err := decode(data, &s); err != nil {
		return err
	}
	if len(r.facts.Streams) == r.streams {
		return errCount
	}
	if s.Index == nil || *s.Index != len(r.facts.Streams) {
		return errOrder
	}
	switch s.Kind {
	case KindVideo, KindAudio, KindSubtitle, KindData, KindAttachment, KindUnknown:
	default:
		return errContent
	}
	if len(s.Dispositions) > wire.MaxDispositions {
		return errCount
	}
	if !names(s.Codec, s.Profile) || !names(s.Dispositions...) || slices.Contains(s.Dispositions, "") ||
		repeated(s.Dispositions) ||
		s.BitRate < 0 || !s.TimeBase.valid() ||
		s.Language != nil && !language.MatchString(*s.Language) ||
		s.Video != nil && s.Kind != KindVideo || s.Audio != nil && s.Kind != KindAudio {
		return errContent
	}
	stream := Stream{
		Index:        *s.Index,
		Kind:         s.Kind,
		Codec:        s.Codec,
		Profile:      s.Profile,
		TimeBase:     s.TimeBase.positive(),
		Start:        moment(s.Start, r.origin),
		Duration:     length(s.Duration),
		End:          moment(s.End, 0),
		BitRate:      s.BitRate,
		Dispositions: s.Dispositions,
	}
	if s.Level != nil {
		level := int(*s.Level)
		stream.Level = &level
	}
	if s.Language != nil {
		stream.Language = *s.Language
	}
	var err error
	switch s.Kind {
	case KindVideo:
		stream.Video, err = s.Video.video()
	case KindAudio:
		stream.Audio, err = s.Audio.audio()
	case KindSubtitle, KindData, KindAttachment, KindUnknown:
	}
	if err != nil {
		return err
	}
	r.facts.Streams = append(r.facts.Streams, stream)
	if r.tags != nil {
		r.tags.Streams = append(r.tags.Streams, nil)
	}
	return nil
}

// repeated says if a text is there twice.
func repeated(texts []string) bool {
	for i, text := range texts {
		if slices.Contains(texts[:i], text) {
			return true
		}
	}
	return false
}

// names says if each text is empty or a technical name.
func names(texts ...string) bool {
	for _, text := range texts {
		if text != "" && !technical.MatchString(text) {
			return false
		}
	}
	return true
}

func (v *videoRecord) video() (*Video, error) {
	if v == nil {
		return &Video{}, nil
	}
	switch v.FieldOrder {
	case "", "progressive", "tt", "bb", "tb", "bt":
	default:
		return nil, errContent
	}
	if min(v.Width, v.Height, v.Depth, v.Rotation) < 0 || v.Rotation > 359 ||
		!v.SAR.valid() || !v.FrameRate.valid() ||
		!names(v.PixelFormat, v.Range, v.Primaries, v.Transfer, v.Matrix) {
		return nil, errContent
	}
	video := &Video{
		Width:             int(v.Width),
		Height:            int(v.Height),
		SampleAspectRatio: v.SAR.positive(),
		FrameRate:         v.FrameRate.positive(),
		PixelFormat:       v.PixelFormat,
		Depth:             int(v.Depth),
		FieldOrder:        v.FieldOrder,
		Rotation:          int(v.Rotation),
		Range:             v.Range,
		Primaries:         v.Primaries,
		Transfer:          v.Transfer,
		Matrix:            v.Matrix,
		HDR10Plus:         v.HDR10Plus,
		KeyFrame:          v.KeyFrame,
	}
	if m := v.Mastering; m != nil {
		if !m.Min.valid() || !m.Max.valid() {
			return nil, errContent
		}
		video.Mastering = &Mastering{Min: m.Min.value(), Max: m.Max.value()}
		colours := []*Chromaticity{&video.Mastering.Red, &video.Mastering.Green, &video.Mastering.Blue}
		if m.Primaries != nil && !chromaticities(m.Primaries[:], colours...) ||
			m.White != nil && !chromaticities(m.White[:], &video.Mastering.White) {
			return nil, errContent
		}
	}
	if l := v.Light; l != nil {
		if min(l.MaxCLL, l.MaxFALL) < 0 {
			return nil, errContent
		}
		video.Light = &Light{MaxCLL: int(l.MaxCLL), MaxFALL: int(l.MaxFALL)}
	}
	if d := v.DolbyVision; d != nil {
		if min(d.Profile, d.Level, d.Compatibility) < 0 {
			return nil, errContent
		}
		video.DolbyVision = &DolbyVision{
			Profile: int(d.Profile), Level: int(d.Level), Compatibility: int(d.Compatibility),
			RPU: d.RPU, EL: d.EL, BL: d.BL,
		}
	}
	return video, nil
}

// chromaticities copies pairs of values, and says if they are valid.
func chromaticities(from []rational, to ...*Chromaticity) bool {
	for i, colour := range to {
		x, y := &from[2*i], &from[2*i+1]
		if !x.valid() || !y.valid() {
			return false
		}
		*colour = Chromaticity{X: x.value(), Y: y.value()}
	}
	return true
}

func (a *audioRecord) audio() (*Audio, error) {
	if a == nil {
		return &Audio{}, nil
	}
	if min(a.SampleRate, a.Channels, a.Depth) < 0 || !names(a.Layout) {
		return nil, errContent
	}
	return &Audio{
		SampleRate: int(a.SampleRate), Channels: int(a.Channels), Layout: a.Layout, Depth: int(a.Depth),
	}, nil
}

func (r *records) addChapter(data []byte) error {
	var c struct {
		Index *int   `json:"index"`
		Start *int64 `json:"start_us"`
		End   *int64 `json:"end_us"`
	}
	if err := decode(data, &c); err != nil {
		return err
	}
	if len(r.facts.Chapters) == r.chapters {
		return errCount
	}
	if c.Index == nil || *c.Index != len(r.facts.Chapters) {
		return errOrder
	}
	r.facts.Chapters = append(r.facts.Chapters, Chapter{Start: moment(c.Start, 0), End: moment(c.End, 0)})
	if r.tags != nil {
		r.tags.Chapters = append(r.tags.Chapters, nil)
	}
	return nil
}

func (r *records) addTags(kind wire.RecordKind, data []byte) error {
	if r.tags == nil {
		return errKind
	}
	var t struct {
		Index *int        `json:"index"`
		Tags  [][2]string `json:"tags"`
	}
	if err := decode(data, &t); err != nil {
		return err
	}
	owner := &r.tags.File
	if kind != wire.RecordFileTags {
		owners := r.tags.Streams
		if kind == wire.RecordChapterTags {
			owners = r.tags.Chapters
		}
		if t.Index == nil || *t.Index < 0 || *t.Index >= len(owners) {
			return errOrder
		}
		owner = &owners[*t.Index]
	} else if t.Index != nil {
		return errContent
	}
	if len(t.Tags) > wire.MaxTags-r.tagCount {
		return errCount
	}
	r.tagCount += len(t.Tags)
	for _, tag := range t.Tags {
		if len(tag[0]) > wire.MaxTagKey || len(tag[1]) > wire.MaxTagValue {
			return errContent
		}
		*owner = append(*owner, Tag{Key: tag[0], Value: tag[1]})
	}
	return nil
}

// addCodecHeader takes the next part of a header, or its size alone if there is
// none or if it is left out.
func (r *records) addCodecHeader(data []byte) error {
	if r.codecHeaders == nil {
		return errKind
	}
	if len(data) < wire.CodecHeaderHead {
		return errContent
	}
	stream, size := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:])
	data = data[wire.CodecHeaderHead:]
	if size > math.MaxInt32 {
		return errContent
	}
	if r.missing == 0 {
		if stream >= wire.MaxStreams || int(stream) != len(r.codecHeaders) {
			return errOrder
		}
		r.codecHeaders = append(r.codecHeaders, CodecHeader{Size: int(size)})
		// The module has the same limits, and must not decide otherwise.
		if size <= wire.MaxCodecHeader && int(size) <= wire.MaxCodecHeaders-r.headerBytes {
			r.missing = int(size)
			r.headerBytes += int(size)
		}
		if r.missing == 0 && len(data) == 0 {
			return nil
		}
	}
	last := len(r.codecHeaders) - 1
	header := &r.codecHeaders[last]
	if int(stream) != last || int(size) != header.Size {
		return errOrder
	}
	if len(data) == 0 || len(data) > r.missing {
		return errContent
	}
	if header.Data == nil {
		header.Data = make([]byte, 0, size)
	}
	header.Data = append(header.Data, data...)
	r.missing -= len(data)
	return nil
}

func (r *records) addTimeBase(data []byte) error {
	if len(data) != wire.TimeBaseSize {
		return errContent
	}
	stream := binary.LittleEndian.Uint32(data)
	base := Rational{
		Num: int32(binary.LittleEndian.Uint32(data[4:])),
		Den: int32(binary.LittleEndian.Uint32(data[8:])),
	}
	if stream >= wire.MaxStreams || base.Num <= 0 || base.Den <= 0 {
		return errContent
	}
	if missing := int(stream) + 1 - len(r.packets.TimeBases); missing > 0 {
		r.packets.TimeBases = append(r.packets.TimeBases, make([]Rational, missing)...)
	}
	if r.packets.TimeBases[stream] != (Rational{}) {
		return errOrder
	}
	r.packets.TimeBases[stream] = base
	return nil
}

func (r *records) addPackets(data []byte) error {
	if len(data) == 0 || len(data)%wire.PacketSize != 0 {
		return errContent
	}
	const known = PacketKey | PacketCorrupt | PacketDiscard | PacketDisposable
	for b := range slices.Chunk(data, wire.PacketSize) {
		stream := binary.LittleEndian.Uint32(b)
		p := Packet{
			Flags:    PacketFlags(binary.LittleEndian.Uint32(b[4:])),
			PTS:      int64(binary.LittleEndian.Uint64(b[8:])),
			DTS:      int64(binary.LittleEndian.Uint64(b[16:])),
			Duration: int64(binary.LittleEndian.Uint64(b[24:])),
			Position: int64(binary.LittleEndian.Uint64(b[32:])),
			Size:     int64(binary.LittleEndian.Uint32(b[40:])),
		}
		if uint64(stream) >= uint64(len(r.packets.TimeBases)) || r.packets.TimeBases[stream] == (Rational{}) {
			return errOrder
		}
		p.Stream = int(stream)
		if p.Flags&^known != 0 || p.Position < -1 || binary.LittleEndian.Uint32(b[44:]) != 0 {
			return errContent
		}
		r.packets.Packets = append(r.packets.Packets, p)
	}
	return nil
}

func (r *records) addKeyFramesFrom(data []byte) error {
	if r.keyFrames != nil {
		return errOrder
	}
	if len(data) != wire.KeyFramesFromSize {
		return errContent
	}
	stream, indexed := binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint32(data[4:])
	if stream >= wire.MaxStreams || indexed > 1 {
		return errContent
	}
	if chosen := r.parameters[0]; chosen != wire.NotSet && chosen != int64(stream) {
		return errContent
	}
	r.keyFrames = &KeyFrames{Stream: int(stream), FromIndex: indexed == 1}
	return nil
}

func (r *records) addKeyFrames(data []byte) error {
	if r.keyFrames == nil {
		return errOrder
	}
	if len(data) == 0 || len(data)%wire.KeyFrameSize != 0 {
		return errContent
	}
	for b := range slices.Chunk(data, wire.KeyFrameSize) {
		us := int64(binary.LittleEndian.Uint64(b))
		start := moment(&us, 0)
		frame := KeyFrame{
			Time:     int64(binary.LittleEndian.Uint64(b[8:])),
			Position: int64(binary.LittleEndian.Uint64(b[16:])),
			Fragment: int64(binary.LittleEndian.Uint64(b[24:])),
		}
		if start == nil || frame.Time == UnknownTicks || frame.Position < -1 || frame.Position >= r.size ||
			frame.Fragment < -1 || frame.Fragment > frame.Position {
			return errContent
		}
		frame.Start = *start
		r.keyFrames.Frames = append(r.keyFrames.Frames, frame)
	}
	return nil
}

func (r *records) addPart(data []byte) error {
	if r.part != nil {
		return errOrder
	}
	if len(data) == 0 || len(data)%wire.PartStreamSize != 0 {
		return errContent
	}
	part, last := &Part{}, -1
	for b := range slices.Chunk(data, wire.PartStreamSize) {
		number := binary.LittleEndian.Uint32(b)
		if number >= wire.MaxStreams {
			return errContent
		}
		stream := int(number)
		if part.Tracks.Film == nil { // which the caller did not have to name
			if r.wanted.Film != nil && stream != *r.wanted.Film {
				return errContent
			}
			part.Tracks.Film = &stream
			if !r.wanted.NoFilm {
				r.boxes.tracks = append(r.boxes.tracks, number+1)
			}
			continue
		}
		r.boxes.tracks = append(r.boxes.tracks, number+1)
		if stream <= last || stream == *part.Tracks.Film || !slices.Contains(r.wanted.Sound, stream) {
			return errContent
		}
		part.Tracks.Sound, last = append(part.Tracks.Sound, stream), stream
	}
	if len(r.boxes.tracks) == 0 {
		return errContent
	}
	part.Tracks.NoFilm = r.wanted.NoFilm
	slices.Sort(r.boxes.tracks) // as they are in the header
	r.part = part
	return nil
}

// addCodecs takes the names of the codecs, of exactly the tracks that the part has.
func (r *records) addCodecs(data []byte) error {
	if r.part == nil || r.ended || r.part.Codecs != nil {
		return errOrder
	}
	var c struct {
		Tracks []struct {
			Index        *int   `json:"index"`
			Codec        string `json:"codec"`
			Supplemental string `json:"supplemental"`
		} `json:"tracks"`
	}
	if err := decode(data, &c); err != nil {
		return err
	}
	tracks := r.part.Tracks
	streams, sounds := tracks.Sound, 0
	if !tracks.NoFilm {
		streams, sounds = append([]int{*tracks.Film}, streams...), 1
	}
	if len(c.Tracks) != len(streams) {
		return errCount
	}
	for i, track := range c.Tracks {
		if track.Index == nil || *track.Index != streams[i] {
			return errOrder
		}
		name, form := track.Codec, filmCodec
		if i >= sounds {
			form = soundCodec
		}
		if track.Supplemental != "" {
			name += " " + track.Supplemental
		}
		if strings.Contains(track.Codec, " ") || name != "" && !form.MatchString(name) {
			return errContent
		}
		r.part.Codecs = append(r.part.Codecs, TrackCodec{
			Stream: streams[i], Codec: track.Codec, Supplemental: track.Supplemental,
		})
	}
	return nil
}

func (r *records) addMedia(data []byte) error {
	if r.part == nil || r.ended {
		return errOrder
	}
	r.filled = r.filled || len(data) > 0
	return r.boxes.add(data)
}

func (r *records) addPartEnd(data []byte) error {
	if r.part == nil || r.ended || r.job == wire.JobHeader && r.part.Codecs == nil {
		return errOrder
	}
	if len(data) != wire.PartEndSize {
		return errContent
	}
	refused, cut := binary.LittleEndian.Uint64(data), binary.LittleEndian.Uint32(data[8:])
	start := int64(binary.LittleEndian.Uint64(data[12:]))
	if refused > math.MaxInt32 || cut > 1 || start > 0 || start < -wire.MaxLead.Microseconds() {
		return errContent
	}
	r.part.Refused, r.part.Cut, r.ended = int(refused), cut == 1, true
	r.part.Start = time.Duration(start) * time.Microsecond
	r.part.Empty = r.job == wire.JobSegment && !r.filled
	return r.boxes.end()
}

// checked returns the bytes of a part that were checked and not returned yet. They are
// valid until the next record.
func (r *records) checked() []byte { return r.boxes.take() }
