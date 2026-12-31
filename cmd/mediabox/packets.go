package main

import (
	"bufio"
	"encoding/json/v2"
	"fmt"
	"io"
	"strconv"

	"github.com/jimeh/mediabox"
)

// packetStream is a stream that has packets.
type packetStream struct {
	Index    int       `json:"index"`
	TimeBase *fraction `json:"time_base"`
}

// flagNames are in the order of the output.
var flagNames = []struct {
	flag mediabox.PacketFlags
	name string
}{
	{mediabox.PacketKey, `"key"`},
	{mediabox.PacketCorrupt, `"corrupt"`},
	{mediabox.PacketDiscard, `"discard"`},
	{mediabox.PacketDisposable, `"disposable"`},
}

// appendPacket appends an object of JSON. There can be millions, and the package
// json would take most of the time of the whole command for them.
func appendPacket(b []byte, p *mediabox.Packet) []byte {
	b = strconv.AppendInt(append(b, `{"stream":`...), int64(p.Stream), 10)
	b = appendKnown(append(b, `,"pts":`...), p.PTS, p.PTS != mediabox.UnknownTicks)
	b = appendKnown(append(b, `,"dts":`...), p.DTS, p.DTS != mediabox.UnknownTicks)
	b = appendKnown(append(b, `,"duration":`...), p.Duration, p.Duration != mediabox.UnknownTicks)
	b = appendKnown(append(b, `,"position":`...), p.Position, p.Position >= 0)
	b = strconv.AppendInt(append(b, `,"size_bytes":`...), p.Size, 10)
	b = append(b, `,"flags":[`...)
	first := true
	for _, f := range flagNames {
		if p.Flags&f.flag == 0 {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = append(b, f.name...)
	}
	return append(b, "]}"...)
}

// appendKnown appends the number, or null if it is not known.
func appendKnown(b []byte, n int64, known bool) []byte {
	if !known {
		return append(b, "null"...)
	}
	return strconv.AppendInt(b, n, 10)
}

// writePackets writes one packet after another, because a second copy of the
// whole list could take gigabytes. Each has a line of its own.
func writePackets(out io.Writer, r result, version string) error {
	streams, list := []byte("null"), "null"
	if r.packets != nil {
		streams, list = []byte("["), "["
		// A run that ends early can have a time base without any packet of the stream.
		listed := make([]bool, len(r.packets.TimeBases))
		for i := range r.packets.Packets {
			listed[r.packets.Packets[i].Stream] = true
		}
		separator := "\n"
		for i, base := range r.packets.TimeBases {
			if !listed[i] {
				continue
			}
			one, err := json.Marshal(packetStream{Index: i, TimeBase: fractionOf(base)})
			if err != nil {
				return err
			}
			streams = append(append(streams, separator...), one...)
			separator = ",\n"
		}
		streams = append(streams, "\n]"...)
	}
	failed, err := json.Marshal(r.failure)
	if err != nil {
		return err
	}
	report, err := json.Marshal(reportOf(r.report, version))
	if err != nil {
		return err
	}

	// The writer keeps its first error, and Flush returns it.
	w := bufio.NewWriterSize(out, 64<<10)
	_, _ = fmt.Fprintf(w, "{\n\"schema_version\": %d,\n\"error\": %s,\n\"streams\": %s,\n\"packets\": %s",
		schemaVersion, escape(failed), escape(streams), list)
	if r.packets != nil {
		var line []byte
		for i := range r.packets.Packets {
			line = append(line[:0], ",\n"...)
			if i == 0 {
				line = append(line[:0], '\n')
			}
			if _, err := w.Write(appendPacket(line, &r.packets.Packets[i])); err != nil {
				return err
			}
		}
		_, _ = w.WriteString("\n]")
	}
	_, _ = fmt.Fprintf(w, ",\n\"report\": %s\n}\n", escape(report))
	return w.Flush()
}
