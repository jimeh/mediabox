// Command player plays one local file in a browser, from segments that mediabox makes. It
// is only for tests of the package by hand. README.md describes it.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jimeh/mediabox"
)

//go:embed page.html
var page []byte

func main() {
	log.SetFlags(0)
	listen := flag.String("listen", "localhost:8080", "the `address` to listen on. Everybody who reaches it can watch the film")
	length := flag.Duration("length", 6*time.Second, "the shortest `time` of a segment")
	sound := flag.String("sound", "", "the `number` of the stream with the sound, or none (default the first one)")
	files := flag.String("files", "internal/embedded/files", "the `folder` with the built files of this version")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "Usage: player [flags] FILE")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := serve(context.Background(), flag.Arg(0), *files, *listen, *sound, *length); err != nil {
		log.Fatal("player: ", err)
	}
}

func serve(ctx context.Context, name, files, listen, sound string, length time.Duration) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	source := mediabox.FromReaderAt(file, info.Size())
	source.Extension = filepath.Ext(name)
	engine, err := mediabox.New(ctx, mediabox.Config{Files: os.DirFS(files)})
	if err != nil {
		return err
	}
	defer func() { _ = engine.Close() }()

	f, err := open(ctx, engine, source, sound, length)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	log.Printf("%d segments. Open http://%s/ and end with Ctrl-C", len(f.cuts)-1, listener.Addr())
	server := &http.Server{Handler: f.handler(), ReadHeaderTimeout: 10 * time.Second}
	return server.Serve(listener)
}

// film is the file, with what all segments need.
type film struct {
	engine   *mediabox.Engine
	source   mediabox.Source
	keys     *mediabox.KeyFrames
	tracks   mediabox.Tracks
	header   []byte
	cuts     []int // where segments start in keys.Frames, and the number of key frames
	playlist string
}

func open(ctx context.Context, engine *mediabox.Engine, source mediabox.Source, sound string, length time.Duration) (*film, error) {
	probe, _, err := engine.Probe(ctx, source, mediabox.ProbeOptions{})
	if err != nil {
		return nil, err
	}
	f := &film{engine: engine, source: source}
	var report mediabox.Report
	if f.keys, report, err = engine.KeyFrames(ctx, source, mediabox.KeyFrameOptions{}); err != nil {
		return nil, err
	}
	log.Printf("Key frames: %d, %s", len(f.keys.Frames), cost(report))
	if len(f.keys.Frames) == 0 {
		return nil, errors.New("the film has no key frame")
	}

	f.tracks.Film = &f.keys.Stream
	if f.tracks.Sound, err = choose(probe.Facts.Streams, sound); err != nil {
		return nil, err
	}
	wanted := len(f.tracks.Sound)
	var header bytes.Buffer
	part, report, err := engine.WriteHeader(ctx, source, &header, mediabox.HeaderOptions{Tracks: f.tracks})
	if err != nil {
		return nil, err
	}
	f.header, f.tracks = header.Bytes(), part.Tracks
	log.Printf("Header: %d bytes, %s", header.Len(), cost(report))
	if len(f.tracks.Sound) < wanted {
		log.Print("The sound is missing, because MP4 cannot have it or it starts too late")
	}

	end := f.keys.Frames[len(f.keys.Frames)-1].Start + time.Second
	if d := probe.Facts.Duration; d != nil {
		end = max(end, *d)
	}
	f.cuts = cuts(f.keys.Frames, length)
	f.playlist = playlist(f.keys.Frames, f.cuts, end)
	return f, nil
}

// choose returns the stream with the sound that the user wants.
func choose(streams []mediabox.Stream, wanted string) ([]int, error) {
	if wanted == "none" {
		return nil, nil
	}
	for _, stream := range streams {
		if stream.Kind == mediabox.KindAudio && (wanted == "" || wanted == strconv.Itoa(stream.Index)) {
			return []int{stream.Index}, nil
		}
	}
	if wanted == "" {
		return nil, nil
	}
	return nil, fmt.Errorf("stream %q is no sound", wanted)
}

// cuts returns the key frames that start a segment, and the number of all key frames. Each
// segment but the last one has at least the given length.
func cuts(frames []mediabox.KeyFrame, length time.Duration) []int {
	cuts := []int{0}
	for i, frame := range frames {
		if frame.Start-frames[cuts[len(cuts)-1]].Start >= max(length, time.Millisecond) {
			cuts = append(cuts, i)
		}
	}
	return append(cuts, len(frames))
}

func playlist(frames []mediabox.KeyFrame, cuts []int, end time.Duration) string {
	var lines strings.Builder
	longest := time.Second
	for i, from := range cuts[:len(cuts)-1] {
		until := end
		if to := cuts[i+1]; to < len(frames) {
			until = frames[to].Start
		}
		length := until - frames[from].Start
		longest = max(longest, length)
		_, _ = fmt.Fprintf(&lines, "#EXTINF:%.6f,\n%d.m4s\n", length.Seconds(), i)
	}
	return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n"+
		"#EXT-X-MAP:URI=\"header.mp4\"\n%s#EXT-X-ENDLIST\n", int64(longest.Round(time.Second).Seconds()), &lines)
}

func (f *film) handler() http.Handler {
	mux := http.NewServeMux()
	fixed := func(pattern, kind string, body []byte) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { send(w, kind, body) })
	}
	fixed("GET /{$}", "text/html; charset=utf-8", page)
	fixed("GET /film.m3u8", "application/vnd.apple.mpegurl", []byte(f.playlist))
	fixed("GET /header.mp4", "video/mp4", f.header)
	mux.HandleFunc("GET /{segment}", f.segment)
	return mux
}

func (f *film) segment(w http.ResponseWriter, r *http.Request) {
	number, known := strings.CutSuffix(r.PathValue("segment"), ".m4s")
	i, err := strconv.Atoi(number)
	if !known || err != nil || i < 0 || i >= len(f.cuts)-1 {
		http.NotFound(w, r)
		return
	}
	// The whole segment is kept, because only its end says that it can be used.
	var body bytes.Buffer
	part, report, err := f.engine.WriteSegment(r.Context(), f.source, &body, mediabox.SegmentOptions{
		Tracks: f.tracks, Keys: f.keys, From: f.cuts[i], To: f.cuts[i+1],
	})
	if err != nil {
		log.Printf("Segment %d: %v", i, err)
		http.Error(w, "the segment cannot be made", http.StatusInternalServerError)
		return
	}
	log.Printf("Segment %d: %.1f MB, %s, %d packets refused, cut short: %t",
		i, float64(body.Len())/1e6, cost(report), part.Refused, part.Cut)
	send(w, "video/mp4", body.Bytes())
}

func cost(r mediabox.Report) string {
	return fmt.Sprintf("%d requests, %.1f MB read, %s", r.Requests, float64(r.ReadBytes)/1e6, r.Total.Round(time.Millisecond))
}

// send never lets the bytes decide what they are.
func send(w http.ResponseWriter, kind string, body []byte) {
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	// The browser went away if this fails.
	_, _ = io.Copy(w, bytes.NewReader(body))
}
