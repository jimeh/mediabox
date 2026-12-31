package main

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jimeh/mediabox"
)

// section is a part of the summary. Its rows have columns.
type section struct {
	title string // or empty
	rows  [][]string
}

// writeSummary writes the facts for people. Nobody should read this with a
// program, so it can change at any time.
func writeSummary(out io.Writer, r result) error {
	facts, tags := r.probe.Facts, r.probe.Tags
	if tags == nil {
		tags = &mediabox.Tags{
			Streams: make([][]mediabox.Tag, len(facts.Streams)), Chapters: make([][]mediabox.Tag, len(facts.Chapters)),
		}
	}
	sections := []section{{rows: fileRows(facts, tags.File)}}
	if len(facts.Streams) > 0 {
		s := section{title: "Streams"}
		for i, stream := range facts.Streams {
			s.rows = append(s.rows, streamRows(stream, tags.Streams[i])...)
		}
		sections = append(sections, s)
	}
	if len(facts.Chapters) > 0 {
		s := section{title: "Chapters"}
		for i, chapter := range facts.Chapters {
			row := []string{"  " + strconv.Itoa(i), clock(chapter.Start), clock(chapter.End)}
			for _, t := range tags.Chapters[i] {
				if strings.EqualFold(t.Key, "title") {
					row = append(row, cleanTag(t.Value))
				}
			}
			s.rows = append(s.rows, row)
		}
		sections = append(sections, s)
	}
	if len(r.report.Warnings) > 0 {
		s := section{title: "Warnings of FFmpeg"}
		for _, w := range r.report.Warnings {
			s.rows = append(s.rows, []string{fmt.Sprintf("  %dx", w.Count), w.Component, w.Template})
		}
		sections = append(sections, s)
	}

	var text bytes.Buffer
	for i, s := range sections {
		if i > 0 {
			text.WriteByte('\n')
		}
		if s.title != "" {
			text.WriteString(s.title + "\n")
		}
		if err := writeRows(&text, s.rows); err != nil {
			return err
		}
	}
	_, err := out.Write(text.Bytes())
	return err
}

// writeRows aligns the columns. It cleans every cell, also those that only have
// technical names, so that none is forgotten.
func writeRows(out io.Writer, rows [][]string) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			if cell != "" {
				cells[i] = clean(cell)
			}
		}
		if _, err := fmt.Fprintln(table, strings.Join(cells, "\t")); err != nil {
			return err
		}
	}
	return table.Flush()
}

func fileRows(f mediabox.Facts, tags []mediabox.Tag) [][]string {
	duration := "unknown"
	if f.Duration != nil {
		duration = clock(f.Duration)
		if f.DurationFrom == mediabox.DurationFromEstimate {
			duration += " (estimate)"
		}
	}
	rows := [][]string{{"Format", f.Format}, {"Duration", duration}}
	if f.BitRate > 0 {
		rows = append(rows, []string{"Bit rate", bitRate(f.BitRate)})
	}
	for _, t := range tags {
		rows = append(rows, []string{"Tag", tagLine(t)})
	}
	return rows
}

func tagLine(t mediabox.Tag) string { return cleanTag(t.Key) + ": " + cleanTag(t.Value) }

// streamRows returns one row with what matters most, and more below it.
func streamRows(s mediabox.Stream, tags []mediabox.Tag) [][]string {
	codec := s.Codec
	if codec == "" {
		codec = "unknown codec"
	}
	if s.Profile != "" {
		codec += " (" + s.Profile + ")"
	}
	words := []string{codec}
	var more []string
	if s.Video != nil {
		cover := slices.Contains(s.Dispositions, "attached_pic")
		words = append(words, videoWords(s.Video, cover)...)
		more = hdrWords(s.Video)
	}
	if s.Audio != nil {
		words = append(words, audioWords(s.Audio)...)
	}
	if s.BitRate > 0 {
		words = append(words, bitRate(s.BitRate))
	}
	words = append(words, s.Dispositions...)

	language := s.Language
	if language == "" {
		language = "-"
	}
	rows := [][]string{{"  " + strconv.Itoa(s.Index), string(s.Kind), language, strings.Join(words, ", ")}}
	if len(more) > 0 {
		rows = append(rows, []string{"", "", "", strings.Join(more, ", ")})
	}
	for _, t := range tags {
		rows = append(rows, []string{"", "", "", tagLine(t)})
	}
	return rows
}

func videoWords(v *mediabox.Video, cover bool) []string {
	var words []string
	if v.Width > 0 && v.Height > 0 {
		words = append(words, fmt.Sprintf("%dx%d", v.Width, v.Height))
	}
	// A cover has a rate too, which means nothing.
	if v.FrameRate.Den > 0 && !cover {
		words = append(words, decimal(v.FrameRate.Float(), 3)+" fps")
	}
	if v.Depth > 0 {
		words = append(words, fmt.Sprintf("%d bit", v.Depth))
	}
	if v.FieldOrder != "" && v.FieldOrder != "progressive" {
		words = append(words, "interlaced")
	}
	if v.Rotation != 0 {
		words = append(words, fmt.Sprintf("rotated %d degrees", v.Rotation))
	}
	return words
}

func hdrWords(v *mediabox.Video) []string {
	var words []string
	switch v.Transfer {
	case "smpte2084":
		words = append(words, "HDR with PQ")
	case "arib-std-b67":
		words = append(words, "HDR with HLG")
	}
	if v.HDR10Plus {
		words = append(words, "HDR10+")
	}
	if d := v.DolbyVision; d != nil {
		words = append(words, fmt.Sprintf("Dolby Vision profile %d.%d", d.Profile, d.Compatibility))
	}
	if m := v.Mastering; m != nil && m.Max.Den > 0 {
		least := ""
		if m.Min.Den > 0 {
			least = decimal(m.Min.Float(), 4) + " "
		}
		words = append(words, "mastered for "+least+"to "+decimal(m.Max.Float(), 4)+" cd/m2")
	}
	if l := v.Light; l != nil {
		if l.MaxCLL > 0 {
			words = append(words, fmt.Sprintf("MaxCLL %d", l.MaxCLL))
		}
		if l.MaxFALL > 0 {
			words = append(words, fmt.Sprintf("MaxFALL %d", l.MaxFALL))
		}
	}
	return words
}

func audioWords(a *mediabox.Audio) []string {
	var words []string
	if layout := layoutOf(a); layout != "" {
		words = append(words, layout)
	} else if a.Channels == 1 {
		words = append(words, "1 channel")
	} else if a.Channels > 0 {
		words = append(words, fmt.Sprintf("%d channels", a.Channels))
	}
	if a.SampleRate > 0 {
		words = append(words, decimal(float64(a.SampleRate)/1000, 3)+" kHz")
	}
	if a.Depth > 0 {
		words = append(words, fmt.Sprintf("%d bit", a.Depth))
	}
	return words
}

// clock returns a time as hours, minutes and seconds.
func clock(d *time.Duration) string {
	if d == nil {
		return "?"
	}
	ms := d.Round(time.Millisecond).Milliseconds()
	sign := ""
	if ms < 0 {
		sign, ms = "-", -ms
	}
	return fmt.Sprintf("%s%d:%02d:%02d.%03d", sign, ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}

func bitRate(bits int64) string {
	switch {
	case bits >= 1e6:
		return fmt.Sprintf("%.1f Mb/s", float64(bits)/1e6)
	case bits >= 1e3:
		return fmt.Sprintf("%.0f kb/s", float64(bits)/1e3)
	}
	return fmt.Sprintf("%d b/s", bits)
}

// decimal returns a number with at most so many digits after the point.
func decimal(f float64, digits int) string {
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(f, 'f', digits, 64), "0"), ".")
}
