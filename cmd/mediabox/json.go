package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"time"

	"github.com/jimeh/mediabox"
)

// The types of the JSON. They belong to this command, so that a change of the Go
// API does not change it. docs/cli.md describes every name. A field that is not
// known is a nil pointer, and so null. A nil slice becomes [].

// schemaVersion has to grow if a field is removed or renamed, or means something
// else. A new field does not count.
const schemaVersion = 1

// probeDocument is what "probe --json" prints.
type probeDocument struct {
	SchemaVersion int      `json:"schema_version"`
	Error         *failure `json:"error"`
	Facts         *facts   `json:"facts"`
	Tags          *tags    `json:"tags"`
	Report        *report  `json:"report"`
}

// failure says why there is no result, or not a whole one.
type failure struct {
	// Reason is one of the library, or reasonOpen.
	Reason     string `json:"reason"`
	Message    string `json:"message"`
	FFmpegCode *int32 `json:"ffmpeg_code"`
}

type facts struct {
	Format       string    `json:"format"`
	Start        *float64  `json:"start_seconds"`
	Duration     *float64  `json:"duration_seconds"`
	DurationFrom *string   `json:"duration_from"`
	BitRate      *int64    `json:"bit_rate"`
	ReadToEnd    bool      `json:"read_to_end"`
	Streams      []stream  `json:"streams"`
	Chapters     []chapter `json:"chapters"`
}

type fraction struct {
	Num int32 `json:"num"`
	Den int32 `json:"den"`
}

type stream struct {
	Index        int       `json:"index"`
	Kind         string    `json:"kind"`
	Codec        *string   `json:"codec"`
	Profile      *string   `json:"profile"`
	Level        *int      `json:"level"`
	Language     *string   `json:"language"`
	Dispositions []string  `json:"dispositions"`
	Start        *float64  `json:"start_seconds"`
	End          *float64  `json:"end_seconds"`
	Duration     *float64  `json:"duration_seconds"`
	BitRate      *int64    `json:"bit_rate"`
	TimeBase     *fraction `json:"time_base"`
	Video        *video    `json:"video"`
	Audio        *audio    `json:"audio"`
}

type video struct {
	Width             *int         `json:"width"`
	Height            *int         `json:"height"`
	SampleAspectRatio *fraction    `json:"sample_aspect_ratio"`
	FrameRate         *fraction    `json:"frame_rate"`
	PixelFormat       *string      `json:"pixel_format"`
	BitDepth          *int         `json:"bit_depth"`
	FieldOrder        *string      `json:"field_order"`
	Rotation          int          `json:"rotation"`
	ColorRange        *string      `json:"color_range"`
	ColorPrimaries    *string      `json:"color_primaries"`
	ColorTransfer     *string      `json:"color_transfer"`
	ColorMatrix       *string      `json:"color_matrix"`
	Mastering         *mastering   `json:"mastering_display"`
	Light             *light       `json:"content_light"`
	HDR10Plus         bool         `json:"hdr10_plus"`
	DolbyVision       *dolbyVision `json:"dolby_vision"`
	KeyFrame          bool         `json:"key_frame_found"`
}

type point struct {
	X *fraction `json:"x"`
	Y *fraction `json:"y"`
}

type mastering struct {
	Red   point     `json:"red"`
	Green point     `json:"green"`
	Blue  point     `json:"blue"`
	White point     `json:"white"`
	Min   *fraction `json:"min_luminance"`
	Max   *fraction `json:"max_luminance"`
}

type light struct {
	MaxCLL  *int `json:"max_cll"`
	MaxFALL *int `json:"max_fall"`
}

type dolbyVision struct {
	Profile       int  `json:"profile"`
	Level         int  `json:"level"`
	Compatibility int  `json:"compatibility"`
	RPU           bool `json:"rpu"`
	EL            bool `json:"enhancement_layer"`
	BL            bool `json:"base_layer"`
}

type audio struct {
	SampleRate    *int    `json:"sample_rate"`
	Channels      *int    `json:"channels"`
	ChannelLayout *string `json:"channel_layout"`
	BitDepth      *int    `json:"bit_depth"`
}

type chapter struct {
	Start *float64 `json:"start_seconds"`
	End   *float64 `json:"end_seconds"`
}

type tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type tags struct {
	File     []tag   `json:"file"`
	Streams  [][]tag `json:"streams"`
	Chapters [][]tag `json:"chapters"`
}

type report struct {
	Versions        versions  `json:"versions"`
	Backend         string    `json:"backend"`
	ReadBytes       int64     `json:"read_bytes"`
	Requests        int64     `json:"requests"`
	OutputBytes     int64     `json:"output_bytes"`
	PeakMemory      *int64    `json:"peak_memory_bytes"`
	Work            float64   `json:"work_seconds"`
	Total           float64   `json:"total_seconds"`
	Warnings        []warning `json:"warnings"`
	DroppedWarnings int       `json:"dropped_warnings"`
}

type versions struct {
	Mediabox     string `json:"mediabox"`
	FFmpeg       string `json:"ffmpeg"`
	ModuleSHA256 string `json:"module_sha256"`
	Facts        int    `json:"facts"`
}

type warning struct {
	Level     string  `json:"level"`
	Component *string `json:"component"`
	Message   string  `json:"message"`
	Count     int     `json:"count"`
}

// optional returns nil for the zero value, which means that something is not known.
func optional[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}

// secondsOf keeps microseconds, which is all that FFmpeg has.
func secondsOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1e6 }

func optionalSeconds(d *time.Duration) *float64 {
	if d == nil {
		return nil
	}
	s := secondsOf(*d)
	return &s
}

func fractionOf(r mediabox.Rational) *fraction {
	if r.Den == 0 {
		return nil
	}
	return &fraction{Num: r.Num, Den: r.Den}
}

func factsOf(f mediabox.Facts) *facts {
	out := &facts{
		Format: f.Format, Start: optionalSeconds(f.Start), Duration: optionalSeconds(f.Duration),
		DurationFrom: optional(string(f.DurationFrom)), BitRate: optional(f.BitRate), ReadToEnd: f.ReadToEnd,
	}
	for _, s := range f.Streams {
		out.Streams = append(out.Streams, stream{
			Index: s.Index, Kind: string(s.Kind), Codec: optional(s.Codec), Profile: optional(s.Profile),
			Level: s.Level, Language: optional(s.Language), Dispositions: s.Dispositions,
			Start: optionalSeconds(s.Start), End: optionalSeconds(s.End), Duration: optionalSeconds(s.Duration),
			BitRate: optional(s.BitRate), TimeBase: fractionOf(s.TimeBase),
			Video: videoOf(s.Video), Audio: audioOf(s.Audio),
		})
	}
	for _, c := range f.Chapters {
		out.Chapters = append(out.Chapters, chapter{Start: optionalSeconds(c.Start), End: optionalSeconds(c.End)})
	}
	return out
}

func videoOf(v *mediabox.Video) *video {
	if v == nil {
		return nil
	}
	out := &video{
		Width: optional(v.Width), Height: optional(v.Height), SampleAspectRatio: fractionOf(v.SampleAspectRatio),
		FrameRate: fractionOf(v.FrameRate), PixelFormat: optional(v.PixelFormat), BitDepth: optional(v.Depth),
		FieldOrder: optional(v.FieldOrder), Rotation: v.Rotation, ColorRange: optional(v.Range),
		ColorPrimaries: optional(v.Primaries), ColorTransfer: optional(v.Transfer), ColorMatrix: optional(v.Matrix),
		HDR10Plus: v.HDR10Plus, KeyFrame: v.KeyFrame,
	}
	if m := v.Mastering; m != nil {
		out.Mastering = &mastering{
			Red: pointOf(m.Red), Green: pointOf(m.Green), Blue: pointOf(m.Blue), White: pointOf(m.White),
			Min: fractionOf(m.Min), Max: fractionOf(m.Max),
		}
	}
	if l := v.Light; l != nil {
		out.Light = &light{MaxCLL: optional(l.MaxCLL), MaxFALL: optional(l.MaxFALL)}
	}
	if d := v.DolbyVision; d != nil {
		out.DolbyVision = &dolbyVision{
			Profile: d.Profile, Level: d.Level, Compatibility: d.Compatibility, RPU: d.RPU, EL: d.EL, BL: d.BL,
		}
	}
	return out
}

func pointOf(c mediabox.Chromaticity) point { return point{X: fractionOf(c.X), Y: fractionOf(c.Y)} }

func audioOf(a *mediabox.Audio) *audio {
	if a == nil {
		return nil
	}
	return &audio{
		SampleRate: optional(a.SampleRate), Channels: optional(a.Channels),
		ChannelLayout: optional(layoutOf(a)), BitDepth: optional(a.Depth),
	}
}

// layoutOf returns the layout, or nothing if FFmpeg only knows the number of channels.
// Its text for that is such as "2 channels".
func layoutOf(a *mediabox.Audio) string {
	if a.Layout == fmt.Sprintf("%d channels", a.Channels) {
		return ""
	}
	return a.Layout
}

func tagsOf(t *mediabox.Tags) *tags {
	if t == nil {
		return nil
	}
	return &tags{File: tagList(t.File), Streams: tagLists(t.Streams), Chapters: tagLists(t.Chapters)}
}

func tagLists(lists [][]mediabox.Tag) [][]tag {
	var out [][]tag
	for _, list := range lists {
		out = append(out, tagList(list))
	}
	return out
}

func tagList(list []mediabox.Tag) []tag {
	var out []tag
	for _, t := range list {
		out = append(out, tag{Key: t.Key, Value: t.Value})
	}
	return out
}

func reportOf(r *mediabox.Report, version string) *report {
	if r == nil {
		return nil
	}
	out := &report{
		Versions: versions{
			Mediabox: version, FFmpeg: r.Version.FFmpeg, ModuleSHA256: r.Version.ModuleSHA256, Facts: r.Version.Facts,
		},
		Backend: r.Backend.String(), ReadBytes: r.ReadBytes, Requests: r.Requests, OutputBytes: r.OutputBytes,
		Work: secondsOf(r.Work), Total: secondsOf(r.Total), DroppedWarnings: r.DroppedWarnings,
	}
	if r.PeakMemory >= 0 {
		out.PeakMemory = &r.PeakMemory
	}
	for _, w := range r.Warnings {
		out.Warnings = append(out.Warnings, warning{
			Level: levelName(w.Level), Component: optional(w.Component), Message: w.Template, Count: w.Count,
		})
	}
	return out
}

// levelName returns FFmpeg's name for the number.
func levelName(level int) string {
	switch level {
	case 0:
		return "panic"
	case 8:
		return "fatal"
	case 16:
		return "error"
	case 24:
		return "warning"
	}
	return "unknown" // The library returns no other level.
}

func writeProbe(out io.Writer, r result, version string) error {
	document := probeDocument{SchemaVersion: schemaVersion, Error: r.failure, Report: reportOf(r.report, version)}
	if r.probe != nil {
		document.Facts, document.Tags = factsOf(r.probe.Facts), tagsOf(r.probe.Tags)
	}
	text, err := json.Marshal(document, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	_, err = out.Write(append(escape(text), '\n'))
	return err
}
