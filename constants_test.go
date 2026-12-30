package mediabox

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/jimeh/mediabox/internal/testbed"
)

func TestConstants(t *testing.T) {
	long := strings.Repeat("0123456789", 21)
	data := []byte("\x01\xffvorbis: %d\nogg demuxer\x00tab\there\x00" + long + "\x00the end")
	for text, want := range map[string]bool{
		"vorbis: %d":  true,
		"ogg demuxer": true,
		"demuxer":     true, // the linker joins the ends of texts
		"the end":     true,
		"here":        true,
		long[:200]:    true, // cut off by the module
		"vorbis":      false,
		"ogg":         false,
		"tab":         false,
		long[:199]:    false,
		"the":         false,
		"nothing":     false,
		"":            false,
	} {
		if got := hasConstant(data, text); got != want {
			t.Errorf("%q: got %v", text, got)
		}
	}
}

func TestDataSection(t *testing.T) {
	section := func(id byte, size uint64, content string) string {
		return string(append([]byte{id}, binary.AppendUvarint(nil, size)...)) + content
	}
	const head = "\x00asm\x01\x00\x00\x00"
	code := section(10, 300, strings.Repeat("c", 300))
	for name, test := range map[string]struct{ module, want string }{
		"the last section":  {head + code + section(11, 4, "data"), "data"},
		"one in the middle": {head + code + section(11, 4, "data") + section(0, 4, "name"), "data"},
		"no data":           {head + code, ""},
		"a size too large":  {head + section(10, 1<<63, "c") + section(11, 4, "data"), ""},
		"data cut off":      {head + section(11, 5, "data"), ""},
		"no size":           {head + "\x0b", ""},
		"half a size":       {head + "\x0b\xff", ""},
		"no sections":       {head, ""},
		"half a header":     {head[:5], ""},
		"nothing":           {"", ""},
	} {
		if got := dataSection([]byte(test.module)); string(got) != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
	if !hasConstant(dataSection(testbed.Guest), "the packet %d is damaged") {
		t.Error("the text of the small module was not found")
	}
}

// The texts that the real module sends are accepted, and most pieces that could
// spell a text of the file are not. Some are, because a constant ends with them.
func TestConstantsOfTheBuiltModule(t *testing.T) {
	known := knownText(builtModule(t))
	for _, text := range []string{
		"A packet is damaged or too large for the memory, so some facts are unknown",
		"Could not find codec parameters for stream %d (%s): %s",
		"Packet corrupt (stream = %d, dts = %s)%s.",
		"mov,mp4,m4a,3gp,3g2,mj2",
		"FFmpeg",
		"ogg", // only the end of another one
	} {
		if !known(text) {
			t.Errorf("%q is not accepted", text)
		}
	}
	for _, text := range []string{"Ho", "lida", "Packet corrupt", "A packet is", "mov,mp4", "_initialize"} {
		if known(text) {
			t.Errorf("%q is accepted", text)
		}
	}
}
