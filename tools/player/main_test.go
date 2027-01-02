package main

import (
	"slices"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// The first segment has all in front of its picture, also if that is longer than a segment. None
// starts behind the end of the film.
func TestCuts(t *testing.T) {
	var frames []mediabox.KeyFrame
	for _, start := range []time.Duration{7, 9, 14, 21, 28} {
		frames = append(frames, mediabox.KeyFrame{Start: start * time.Second})
	}
	if got, want := cuts(frames, 0, 6*time.Second, 28*time.Second), []int{0, 1, 3, 5}; !slices.Equal(got, want) {
		t.Errorf("the segments start at %v, want %v", got, want)
	}
}

// A list can come from a hostile file, so its times can also repeat and go back. The pictures of this one start
// later than its sound. A sound that begins late and ends early has the same segments with the same lengths, and
// two of them are marked as missing. The one in which it begins is not.
func TestPlaylist(t *testing.T) {
	var frames []mediabox.KeyFrame
	for _, start := range []float64{0.5, 2, 4.5, 4.5, 1, 6.5, 8.5, 11, 13} {
		frames = append(frames, mediabox.KeyFrame{Start: time.Duration(start * float64(time.Second))})
	}
	start := -100 * time.Millisecond // the time that a decoder needs before the start of the file
	list := segments(frames, cuts(frames, start, 4*time.Second, 20*time.Second), start, 14*time.Second)
	const head = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:5
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES
#EXT-X-MAP:URI="header.mp4"
`
	for _, test := range []struct {
		name  string
		sound *mediabox.Stream
		want  string
	}{
		{"picture", nil, head + `#EXTINF:4.600000,
0.m4s
#EXTINF:4.000000,
1.m4s
#EXTINF:4.500000,
2.m4s
#EXTINF:1.000000,
3.m4s
#EXT-X-ENDLIST
`},
		{"sound", &mediabox.Stream{Start: new(4500 * time.Millisecond), End: new(13 * time.Second)}, head + `#EXT-X-GAP
#EXTINF:4.600000,
0.m4s
#EXTINF:4.000000,
1.m4s
#EXTINF:4.500000,
2.m4s
#EXT-X-GAP
#EXTINF:1.000000,
3.m4s
#EXT-X-ENDLIST
`},
	} {
		if got := playlist(list, test.sound); got != test.want {
			t.Errorf("%s: got:\n%s\nwant:\n%s", test.name, got, test.want)
		}
	}
}

// All sounds are one group, and CODECS has each of their codecs once, or is missing if one has no name. Nothing
// in a title can end its text, begin a line or name a variable.
func TestVariants(t *testing.T) {
	named := func(stream int, title, language, codec string, channels int) sound {
		facts := mediabox.Stream{Index: stream, Language: language, Codec: "x", Audio: &mediabox.Audio{SampleRate: 48000, Channels: channels}}
		return sound{stream, nameOf(facts, []mediabox.Tag{{Key: "TITLE", Value: title}}), codec, language, channels}
	}
	f := &film{
		picture: mediabox.TrackCodec{Codec: "hvc1.2.4.L150.90", Supplemental: "dvh1.08.06/db1p"},
		colours: "PQ", rate: 5e6,
		sounds: []sound{
			named(1, "A\",URI=\"http://x/\r\n#EXT-X-ENDLIST\u2028{$y}", "en", "mp4a.40.2", 2),
			named(2, "Same", "en", "ac-3", 6),
			named(4, "Same", "de", "mp4a.40.2", 6),
			named(5, "", "", "", 0),
		},
	}
	const one = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="sounds",NAME="1: A,URI=http://x/#EXT-X-ENDLIST$y}, en, x, 2 channels, 48000 Hz",DEFAULT=`
	const two = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="sounds",NAME="2: Same, en, x, 6 channels, 48000 Hz",DEFAULT=`
	const four = `#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="sounds",NAME="4: Same, de, x, 6 channels, 48000 Hz",DEFAULT=`
	const head = "#EXTM3U\n#EXT-X-VERSION:7\n"
	for numbers, want := range map[string]string{
		"4,1,2": head +
			four + `YES,AUTOSELECT=YES,LANGUAGE="de",CHANNELS="6",URI="sound-4/list.m3u8"
` + one + `NO,AUTOSELECT=YES,LANGUAGE="en",CHANNELS="2",URI="sound-1/list.m3u8"
` + two + `NO,AUTOSELECT=NO,LANGUAGE="en",CHANNELS="6",URI="sound-2/list.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=5000000,CODECS="hvc1.2.4.L150.90,mp4a.40.2,ac-3",SUPPLEMENTAL-CODECS="dvh1.08.06/db1p",VIDEO-RANGE=PQ,AUDIO="sounds"
picture/list.m3u8
`,
		"2,5": head +
			two + `YES,AUTOSELECT=YES,LANGUAGE="en",CHANNELS="6",URI="sound-2/list.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="sounds",NAME="5: x, 0 channels, 48000 Hz",DEFAULT=NO,AUTOSELECT=YES,URI="sound-5/list.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=5000000,VIDEO-RANGE=PQ,AUDIO="sounds"
picture/list.m3u8
`,
	} {
		if got, err := f.variants(numbers); got != want || err != nil {
			t.Errorf("%s: got %v:\n%s\nwant:\n%s", numbers, err, got, want)
		}
	}
	for _, numbers := range []string{"3", "1,1", "1,"} {
		if _, err := f.variants(numbers); err == nil {
			t.Errorf("%q is accepted", numbers)
		}
	}
}
