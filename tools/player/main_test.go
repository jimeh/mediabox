package main

import (
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// A list can come from a hostile file, so its times can also repeat and go back. The pictures of this
// one start later than its sound.
func TestPlaylist(t *testing.T) {
	var frames []mediabox.KeyFrame
	for _, start := range []float64{0.5, 2, 4.5, 4.5, 1, 6.5, 8.5, 11} {
		frames = append(frames, mediabox.KeyFrame{Start: time.Duration(start * float64(time.Second))})
	}
	got := playlist(frames, cuts(frames, 4*time.Second, 12*time.Second), 12*time.Second)
	want := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:5
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-MAP:URI="header.mp4"
#EXTINF:4.500000,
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
