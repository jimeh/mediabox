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

// A list can come from a hostile file, so its times can also repeat and go back. The pictures of this
// one start later than its sound.
func TestPlaylist(t *testing.T) {
	var frames []mediabox.KeyFrame
	for _, start := range []float64{0.5, 2, 4.5, 4.5, 1, 6.5, 8.5, 11} {
		frames = append(frames, mediabox.KeyFrame{Start: time.Duration(start * float64(time.Second))})
	}
	start := -100 * time.Millisecond // the time that a decoder needs before the start of the file
	got := playlist(frames, cuts(frames, start, 4*time.Second, 12*time.Second), start, 12*time.Second)
	want := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:5
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES
#EXT-X-MAP:URI="header.mp4"
#EXTINF:4.600000,
0.m4s
#EXTINF:4.000000,
1.m4s
#EXTINF:3.500000,
2.m4s
#EXT-X-ENDLIST
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
