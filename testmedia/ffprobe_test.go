package testmedia

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jimeh/mediabox"
)

// These types are the parts of ffprobe's output that are compared.
type (
	probed struct {
		Format   probedFormat    `json:"format"`
		Streams  []probedStream  `json:"streams"`
		Chapters []probedChapter `json:"chapters"`
		Frames   []probedFrame   `json:"frames"`
		Packets  []probedPacket  `json:"packets"`
	}
	probedFormat struct {
		Name     string `json:"format_name"`
		Start    string `json:"start_time"`
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
		Tags     tags   `json:"tags"`
	}
	probedStream struct {
		HeaderSize int    `json:"extradata_size"`
		HeaderHash string `json:"extradata_hash"`

		Kind        string         `json:"codec_type"`
		Codec       string         `json:"codec_name"`
		Profile     string         `json:"profile"`
		Level       *int           `json:"level"`
		TimeBase    string         `json:"time_base"`
		Start       string         `json:"start_time"`
		Duration    string         `json:"duration"`
		BitRate     string         `json:"bit_rate"`
		Disposition map[string]int `json:"disposition"`
		Tags        tags           `json:"tags"`

		Width       int    `json:"width"`
		Height      int    `json:"height"`
		AverageRate string `json:"avg_frame_rate"`
		EvenRate    string `json:"r_frame_rate"`
		FieldOrder  string `json:"field_order"`
		picture

		SampleRate string `json:"sample_rate"`
		Channels   int    `json:"channels"`
		Layout     string `json:"channel_layout"`
		Bits       int    `json:"bits_per_sample"`
		RawBits    string `json:"bits_per_raw_sample"`
	}
	probedChapter struct {
		Start string `json:"start_time"`
		End   string `json:"end_time"`
		Tags  tags   `json:"tags"`
	}
	probedFrame struct {
		Stream int `json:"stream_index"`
		picture
	}
	// picture is what a stream and its first picture can both say.
	picture struct {
		SampleRatio string     `json:"sample_aspect_ratio"`
		PixelFormat string     `json:"pix_fmt"`
		Range       string     `json:"color_range"`
		Primaries   string     `json:"color_primaries"`
		Transfer    string     `json:"color_transfer"`
		Matrix      string     `json:"color_space"`
		Side        []sideData `json:"side_data_list"`
	}
	sideData struct {
		Type string `json:"side_data_type"`

		Rotation float64 `json:"rotation"`

		RedX   string `json:"red_x"`
		RedY   string `json:"red_y"`
		GreenX string `json:"green_x"`
		GreenY string `json:"green_y"`
		BlueX  string `json:"blue_x"`
		BlueY  string `json:"blue_y"`
		WhiteX string `json:"white_point_x"`
		WhiteY string `json:"white_point_y"`
		Min    string `json:"min_luminance"`
		Max    string `json:"max_luminance"`

		MaxCLL  int `json:"max_content"`
		MaxFALL int `json:"max_average"`

		Profile       int `json:"dv_profile"`
		Level         int `json:"dv_level"`
		RPU           int `json:"rpu_present_flag"`
		EL            int `json:"el_present_flag"`
		BL            int `json:"bl_present_flag"`
		Compatibility int `json:"dv_bl_signal_compatibility_id"`
	}
	probedPacket struct {
		Stream   int    `json:"stream_index"`
		PTS      *int64 `json:"pts"`
		DTS      *int64 `json:"dts"`
		Duration *int64 `json:"duration"`
		Size     string `json:"size"`
		Position string `json:"pos"`
		Flags    string `json:"flags"`
	}
)

// tags keeps the order, and names that come more than once.
type tags []mediabox.Tag

func (t *tags) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil {
			return err
		}
		name := key.String()
		value, err := d.ReadToken()
		if err != nil {
			return err
		}
		*t = append(*t, mediabox.Tag{Key: name, Value: value.String()})
	}
	_, err := d.ReadToken()
	return err
}

// limited returns the tags as mediabox shortens them: a name to 128 bytes, a
// text to 4 KiB, and all that are too many are left out.
func (t tags) limited(left *int) tags {
	list := slices.Clone(t[:min(len(t), *left)])
	*left -= len(list)
	for i := range list {
		list[i].Key, list[i].Value = shortened(list[i].Key, 128), shortened(list[i].Value, 4096)
	}
	return list
}

func shortened(text string, most int) string {
	if len(text) <= most {
		return text
	}
	for !utf8.RuneStart(text[most]) {
		most--
	}
	return text[:most]
}

// ask runs ffprobe for a file.
func ask(t testing.TB, m medium, flags ...string) probed {
	t.Helper()
	if _, err := os.Stat(ffprobe); err != nil {
		t.Skip("there is no ffprobe here, run: mise run test:media")
	}
	command := exec.CommandContext(t.Context(), ffprobe,
		append([]string{"-v", "error", "-of", "json=compact=1"}, append(flags, m.path)...)...)
	var complaints bytes.Buffer
	command.Stderr = &complaints
	out, err := command.Output()
	if err != nil {
		t.Fatalf("ffprobe: %v\n%s", err, complaints.String())
	}
	var p probed
	if err := json.Unmarshal(out, &p, jsontext.AllowDuplicateNames(true)); err != nil {
		t.Fatal(err)
	}
	return p
}

// fields has a line of text for each fact that is known.
type fields map[string]string

func (f fields) set(name, value string) {
	if value != "" {
		f[name] = value
	}
}

func (f fields) number(name string, value int64) {
	if value != 0 {
		f[name] = strconv.FormatInt(value, 10)
	}
}

func (f fields) tags(prefix string, list []mediabox.Tag) {
	for _, tag := range list {
		name := prefix + "tag " + tag.Key
		for i := 2; f[name] != ""; i++ {
			name = fmt.Sprintf("%stag %s #%d", prefix, tag.Key, i)
		}
		f[name] = strconv.Quote(tag.Value)
	}
}

func ours(p *mediabox.Probe) fields {
	f := fields{}
	f.set("format", p.Facts.Format)
	if p.Facts.Start != nil {
		f.set("start", seconds(*p.Facts.Start))
	}
	if p.Facts.Duration != nil {
		f.set("duration", seconds(*p.Facts.Duration))
	}
	f.number("bit rate", p.Facts.BitRate)
	f.tags("", p.Tags.File)
	for i, c := range p.Facts.Chapters {
		prefix := fmt.Sprintf("chapter %d ", i)
		if c.Start != nil {
			f.set(prefix+"start", seconds(*c.Start))
		}
		if c.End != nil {
			f.set(prefix+"end", seconds(*c.End))
		}
		f.tags(prefix, p.Tags.Chapters[i])
	}
	for i, s := range p.Facts.Streams {
		f.stream(fmt.Sprintf("stream %d ", i), s)
		f.tags(fmt.Sprintf("stream %d ", i), p.Tags.Streams[i])
	}
	return f
}

func (f fields) stream(prefix string, s mediabox.Stream) {
	f.set(prefix+"kind", string(s.Kind))
	f.set(prefix+"codec", s.Codec)
	f.set(prefix+"profile", s.Profile)
	if s.Level != nil {
		f.set(prefix+"level", strconv.Itoa(*s.Level))
	}
	f.set(prefix+"time base", ratio(s.TimeBase))
	if s.Start != nil {
		f.set(prefix+"start", seconds(*s.Start))
	}
	if s.Duration != nil {
		f.set(prefix+"duration", seconds(*s.Duration))
	}
	if s.End != nil {
		f.set(prefix+"end", seconds(*s.End))
	}
	f.number(prefix+"bit rate", s.BitRate)
	f.set(prefix+"dispositions", strings.Join(slices.Sorted(slices.Values(s.Dispositions)), " "))
	f.set(prefix+"language", s.Language)
	if v := s.Video; v != nil {
		f.number(prefix+"width", int64(v.Width))
		f.number(prefix+"height", int64(v.Height))
		f.number(prefix+"depth", int64(v.Depth))
		f.set(prefix+"pixel shape", ratio(v.SampleAspectRatio))
		f.set(prefix+"frame rate", ratio(v.FrameRate))
		f.set(prefix+"pixel format", v.PixelFormat)
		f.set(prefix+"field order", v.FieldOrder)
		f.number(prefix+"rotation", int64(v.Rotation))
		f.set(prefix+"range", v.Range)
		f.set(prefix+"primaries", v.Primaries)
		f.set(prefix+"transfer", v.Transfer)
		f.set(prefix+"matrix", v.Matrix)
		if m := v.Mastering; m != nil {
			f.set(prefix+"mastering", fmt.Sprint(
				ratio(m.Red.X), " ", ratio(m.Red.Y), " ", ratio(m.Green.X), " ", ratio(m.Green.Y), " ",
				ratio(m.Blue.X), " ", ratio(m.Blue.Y), " ", ratio(m.White.X), " ", ratio(m.White.Y), " ",
				ratio(m.Min), " ", ratio(m.Max)))
		}
		if l := v.Light; l != nil {
			f.set(prefix+"light", fmt.Sprint(l.MaxCLL, " ", l.MaxFALL))
		}
		if v.HDR10Plus {
			f.set(prefix+"hdr10+", "yes")
		}
		if d := v.DolbyVision; d != nil {
			f.set(prefix+"dolby vision", fmt.Sprintf("profile %d level %d compatibility %d rpu %t el %t bl %t",
				d.Profile, d.Level, d.Compatibility, d.RPU, d.EL, d.BL))
		}
	}
	if a := s.Audio; a != nil {
		f.number(prefix+"sample rate", int64(a.SampleRate))
		f.number(prefix+"channels", int64(a.Channels))
		f.set(prefix+"layout", a.Layout)
		f.number(prefix+"depth", int64(a.Depth))
	}
}

// theirs has the same fields as ours, with so many tags. When a stream ends is
// only in the packets.
func theirs(p, pictures, all probed, left int) fields {
	f := fields{}
	f.set("format", p.Format.Name)
	f.set("start", p.Format.Start)
	f.set("duration", p.Format.Duration)
	f.set("bit rate", p.Format.BitRate)
	f.tags("", p.Format.Tags.limited(&left))
	origin := number(p.Format.Start)
	for i, s := range p.Streams {
		prefix := fmt.Sprintf("stream %d ", i)
		f.probedStream(prefix, s)
		f.tags(prefix, s.Tags.limited(&left))
		if s.Kind == "video" {
			f.video(prefix, s)
			// What the first picture says is more exact.
			for _, frame := range pictures.Frames {
				if frame.Stream == i {
					f.picture(prefix, frame.picture)
					break
				}
			}
		}
		f.set(prefix+"start", after(s.Start, origin))
		f.set(prefix+"duration", s.Duration)
		if last, ok := lastEnd(s, i, all.Packets); ok {
			f.set(prefix+"end", fmt.Sprintf("%.6f", last-origin))
		}
	}
	for i, c := range p.Chapters {
		prefix := fmt.Sprintf("chapter %d ", i)
		f.set(prefix+"start", after(c.Start, origin))
		f.set(prefix+"end", after(c.End, origin))
		f.tags(prefix, c.Tags.limited(&left))
	}
	return f
}

func (f fields) probedStream(prefix string, s probedStream) {
	if s.Kind == "" {
		s.Kind = "unknown"
	}
	f.set(prefix+"kind", s.Kind)
	f.set(prefix+"codec", s.Codec)
	if _, err := strconv.Atoi(s.Profile); err != nil && s.Profile != "unknown" {
		f.set(prefix+"profile", s.Profile)
	}
	if s.Level != nil && *s.Level >= 0 {
		f.set(prefix+"level", strconv.Itoa(*s.Level))
	}
	f.set(prefix+"time base", s.TimeBase)
	f.set(prefix+"bit rate", s.BitRate)
	var dispositions []string
	for _, name := range slices.Sorted(maps.Keys(s.Disposition)) {
		if s.Disposition[name] != 0 {
			dispositions = append(dispositions, name)
		}
	}
	f.set(prefix+"dispositions", strings.Join(dispositions, " "))
	for _, tag := range s.Tags {
		if tag.Key == "language" && tag.Value != "und" {
			f.set(prefix+"language", tag.Value)
		}
	}
	if s.SampleRate != "0" {
		f.set(prefix+"sample rate", s.SampleRate)
	}
	f.number(prefix+"channels", int64(s.Channels))
	if s.Layout != "unknown" {
		f.set(prefix+"layout", s.Layout)
	}
	if s.Kind == "audio" {
		f.number(prefix+"depth", int64(s.Bits))
		f.set(prefix+"depth", s.RawBits)
	}
}

func (f fields) video(prefix string, s probedStream) {
	f.number(prefix+"width", int64(s.Width))
	f.number(prefix+"height", int64(s.Height))
	if s.FieldOrder != "unknown" {
		f.set(prefix+"field order", s.FieldOrder)
	}
	if s.AverageRate != "0/0" {
		f.set(prefix+"frame rate", s.AverageRate)
	}
	f.picture(prefix, s.picture)
}

func (f fields) picture(prefix string, p picture) {
	if p.SampleRatio != "0:1" {
		f.set(prefix+"pixel shape", strings.Replace(p.SampleRatio, ":", "/", 1))
	}
	f.set(prefix+"pixel format", p.PixelFormat)
	if digits := depth.FindStringSubmatch(p.PixelFormat); digits != nil {
		f.set(prefix+"depth", digits[1])
	} else if p.PixelFormat != "" {
		f.set(prefix+"depth", "8")
	}
	for name, value := range map[string]string{
		"range": p.Range, "primaries": p.Primaries, "transfer": p.Transfer, "matrix": p.Matrix,
	} {
		if value != "unknown" && value != "reserved" {
			f.set(prefix+name, value)
		}
	}
	for _, s := range p.Side {
		switch s.Type {
		case "Display Matrix":
			f.number(prefix+"rotation", (int64(math.Trunc(s.Rotation))%360+360)%360)
		case "Mastering display metadata":
			f.set(prefix+"mastering", strings.Join([]string{
				s.RedX, s.RedY, s.GreenX, s.GreenY, s.BlueX, s.BlueY, s.WhiteX, s.WhiteY, s.Min, s.Max,
			}, " "))
		case "Content light level metadata":
			if s.MaxCLL != 0 || s.MaxFALL != 0 {
				f.set(prefix+"light", fmt.Sprint(s.MaxCLL, " ", s.MaxFALL))
			}
		case "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)":
			f.set(prefix+"hdr10+", "yes")
		case "DOVI configuration record":
			f.set(prefix+"dolby vision", fmt.Sprintf("profile %d level %d compatibility %d rpu %t el %t bl %t",
				s.Profile, s.Level, s.Compatibility, s.RPU != 0, s.EL != 0, s.BL != 0))
		}
	}
}

// depth finds the bits of a colour in the name of a pixel format, which has none
// if they are 8.
var depth = regexp.MustCompile(`p(\d+)[lb]e$`)

// number is a number of ffprobe, or 0 if it does not know it.
func number(text string) float64 {
	n, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0
	}
	return n
}

// after is a time of ffprobe as one after origin.
func after(text string, origin float64) string {
	if text == "" {
		return ""
	}
	return fmt.Sprintf("%.6f", number(text)-origin)
}

func parts(ratio string) (float64, float64) {
	num, den, _ := strings.Cut(ratio, "/")
	return number(num), number(den)
}

// lastEnd is when the last packet of a stream ends that is shown or played.
func lastEnd(s probedStream, index int, all []probedPacket) (float64, bool) {
	num, den := parts(s.TimeBase)
	last, found := int64(math.MinInt64), false
	for _, p := range all {
		if p.Stream != index || p.PTS == nil || strings.Contains(p.Flags, "D") {
			continue
		}
		end := *p.PTS
		if p.Duration != nil {
			end += *p.Duration
		}
		last, found = max(last, end), true
	}
	return float64(last) * num / den, found
}

// The facts are those of ffprobe, except for the differences in differences.txt
// and those that explained knows.
func TestFFprobe(t *testing.T) {
	files := media(t, "files", "long", "public")
	allowed := table(t, "differences.txt", 5)
	each(t, files, func(t *testing.T, m medium) {
		plain := ask(t, m, "-show_format", "-show_streams", "-show_chapters")
		pictures := ask(t, m, "-select_streams", "v", "-show_frames", "-read_intervals", "%+#8")
		all := ask(t, m, "-show_entries", "packet=stream_index,pts,duration,flags")
		found, report := probe(t, m, mediabox.Native)
		tags := math.MaxInt
		if warned(report, tooManyTags) {
			tags = len(allTags(found))
		}
		us, them := ours(found), theirs(plain, pictures, all, tags)

		names := maps.Clone(us)
		maps.Copy(names, them)
		for _, name := range slices.Sorted(maps.Keys(names)) {
			at := slices.IndexFunc(allowed, func(row []string) bool { return row[0] == m.name && row[1] == name })
			different := us[name] != them[name] && !explained(name, us[name], them[name], found.Facts, plain)
			switch {
			case at < 0 && different:
				t.Errorf("a new difference: %s | %s | %s | %s |", m.name, name, us[name], them[name])
			case at >= 0 && (!different || allowed[at][2] != us[name] || allowed[at][3] != them[name]):
				t.Errorf("a line that is not right any more: %s\nnow it is %q and ffprobe says %q",
					strings.Join(allowed[at], " | "), us[name], them[name])
			}
		}
		for _, row := range allowed {
			if _, known := names[row[1]]; row[0] == m.name && !known {
				t.Errorf("a line about a fact that neither has: %s", strings.Join(row, " | "))
			}
		}
	})
}

// Both runners return the same codec headers, and those are the ones that ffprobe
// has when it only opens the file.
func TestCodecHeaders(t *testing.T) {
	files := media(t, "files", "long", "public")
	each(t, files, func(t *testing.T, m medium) {
		theirs := ask(t, m, "-nofind_stream_info", "-show_entries", "stream=index,extradata_size,extradata_hash",
			"-show_data_hash", "sha256").Streams
		for _, backend := range backends {
			found, report, err := engine(t, backend).Probe(t.Context(), m.open(t), mediabox.ProbeOptions{CodecHeaders: true})
			if err != nil {
				t.Fatalf("%v: %v, %+v", backend, err, report)
			}
			if len(found.CodecHeaders) != len(found.Facts.Streams) || len(theirs) > len(found.CodecHeaders) {
				t.Fatalf("%v: %d codec headers for %d streams, and ffprobe has %d",
					backend, len(found.CodecHeaders), len(found.Facts.Streams), len(theirs))
			}
			for i, header := range found.CodecHeaders {
				var want probedStream // the streams that only show up later have none
				if i < len(theirs) {
					want = theirs[i]
				}
				if header.Size != want.HeaderSize {
					t.Errorf("%v: stream %d has %d bytes, and ffprobe says %d", backend, i, header.Size, want.HeaderSize)
				}
				if header.Data == nil {
					// Only a large one may be left out. All of these files together have
					// less than the limit for all.
					if header.Size > 0 && header.Size <= 256<<10 {
						t.Errorf("%v: stream %d is left out with %d bytes", backend, i, header.Size)
					}
					continue
				}
				if hash := fmt.Sprintf("SHA256:%x", sha256.Sum256(header.Data)); hash != want.HeaderHash {
					t.Errorf("%v: stream %d has %s, and ffprobe says %s", backend, i, hash, want.HeaderHash)
				}
			}
		}
	})
}

// explained says if a difference is one that many files have for the same
// reason, and that is right.
func explained(name, us, them string, facts mediabox.Facts, p probed) bool {
	away := math.Abs(number(us) - number(them))
	mp4 := strings.HasPrefix(facts.Format, "mov,")
	mpeg := facts.Format == "mpegts" || facts.Format == "mpeg"
	// Only the last fragments are read, so the size of a stream is not known.
	fragments := mp4 && (facts.DurationFrom == mediabox.DurationFromIndex || facts.DurationFrom == mediabox.DurationFromTail)

	var stream int
	if _, err := fmt.Sscanf(name, "stream %d", &stream); err != nil {
		switch name {
		case "duration":
			// FFmpeg adds two times that were rounded to microseconds.
			return us != "" && them != "" && away < 0.0000015
		case "bit rate":
			// It follows from the duration.
			return fragments && us != "" && them != "" && away <= 1
		}
		return false
	}
	_, field, _ := strings.Cut(strings.TrimPrefix(name, "stream "), " ")
	s := facts.Streams[stream]
	switch field {
	case "start", "duration":
		// FFmpeg gives the times of the file to a stream of which it saw none.
		return us == "" && (field == "start" && number(them) == 0 || them == p.Format.Duration)
	case "bit rate":
		return fragments && us == ""
	case "layout":
		// ffprobe leaves out a layout that only says how many channels there are.
		return them == "" && us == fmt.Sprintf("%d channels", s.Audio.Channels)
	case "frame rate":
		// docs/probing.md says when the even rate is taken.
		rate, per := parts(them)
		return us == p.Streams[stream].EvenRate && per > 0 &&
			math.Abs(rate/per-s.Video.FrameRate.Float()) < 0.03*s.Video.FrameRate.Float()
	case "end":
		if us == "" {
			// Not known in other containers, and in Matroska only for picture and
			// sound.
			matroska := strings.HasPrefix(facts.Format, "matroska") &&
				(s.Kind == mediabox.KindVideo || s.Kind == mediabox.KindAudio)
			return !mp4 && !mpeg && !matroska
		}
		if them == "" {
			return false
		}
		if s.Kind == mediabox.KindAudio && number(us) < number(them) {
			// FFmpeg measures the end with whole PES packets, and counts one frame of
			// sound for each. The ones after it in the last PES packet are missing.
			//
			// The header of an MP4 file can end the sound within its last packet.
			return mpeg && away < 0.1 || mp4 && away < 0.032
		}
		// The header rounds the end to its own unit, which is mostly 1 ms.
		return mp4 && !fragments && away <= 0.001
	}
	return false
}
