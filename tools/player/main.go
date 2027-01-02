// Command player plays local files in a browser, from segments that mediabox makes, and looks for
// clicks in their sound. It is only for tests of the package by hand. README.md describes it.
package main

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jimeh/mediabox"
)

//go:embed page.html page.js clicks.js gaps.js
var static embed.FS

func main() {
	log.SetFlags(0)
	listen := flag.String("listen", "localhost:8080", "the `address` to listen on. Everybody who reaches it can watch the films")
	length := flag.Duration("length", 6*time.Second, "the shortest `time` of a segment")
	files := flag.String("files", "internal/embedded/files", "the `folder` with the built files of this version")
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), "Usage: player [flags] FILE_OR_FOLDER...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := serve(context.Background(), flag.Args(), *files, *listen, *length); err != nil {
		log.Fatal("player: ", err)
	}
}

func serve(ctx context.Context, names []string, built, listen string, length time.Duration) error {
	files, err := find(names)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("there are no files in it")
	}
	engine, err := mediabox.New(ctx, mediabox.Config{Files: os.DirFS(built)})
	if err != nil {
		return err
	}
	defer func() { _ = engine.Close() }()
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	log.Printf("%d files. Open http://%s/ and end with Ctrl-C", len(files), listener.Addr())
	l := &library{engine: engine, files: files, length: length, films: map[string]*entry{}}
	server := &http.Server{Handler: l.handler(), ReadHeaderTimeout: 10 * time.Second}
	return server.Serve(listener)
}

// file is one that the page can play. Its name is for the page, and starts with the last part of what
// the user named.
type file struct{ path, name string }

// find returns the files, and those in the folders and below.
func find(names []string) ([]file, error) {
	var files []file
	for _, name := range names {
		info, err := os.Stat(name)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, file{name, filepath.Base(name)})
			continue
		}
		real, err := filepath.EvalSymlinks(name) // because WalkDir does not go into a link
		if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(real, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() && !strings.HasPrefix(d.Name(), ".") {
				short, err := filepath.Rel(real, path)
				files = append(files, file{path, filepath.ToSlash(filepath.Join(filepath.Base(name), short))})
				return err
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// library has all files that the page can play.
type library struct {
	engine *mediabox.Engine
	files  []file
	length time.Duration

	mu    sync.Mutex
	films map[string]*entry // by the number of the file and the sound
}

// entry is a film that is opened when somebody first asks for it.
type entry struct {
	mu   sync.Mutex
	film *film
}

// open returns a film with one of its sounds. A film that failed is tried again the next time.
func (l *library) open(ctx context.Context, number int, sound string) (*film, error) {
	key := fmt.Sprintf("%d/%s", number, sound)
	l.mu.Lock()
	e := l.films[key]
	if e == nil {
		e = &entry{}
		l.films[key] = e
	}
	l.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.film != nil {
		return e.film, nil
	}
	path := l.files[number].path
	log.Printf("%s:", path)
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil {
		source := mediabox.FromReaderAt(file, info.Size())
		source.Extension = filepath.Ext(path)
		e.film, err = open(ctx, l.engine, source, sound, l.length)
	}
	if err != nil {
		_ = file.Close()
		log.Print("It cannot be played: ", err)
	}
	return e.film, err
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
	info     []byte
}

// info is what the page has to know about a film.
type info struct {
	Starts []float64 `json:"starts"` // of the segments, in seconds
	Sounds []sound   `json:"sounds"`
	Sound  int       `json:"sound"` // the one that is played, or -1
	Notes  []string  `json:"notes"`
}

type sound struct {
	Stream int    `json:"stream"`
	Text   string `json:"text"`
}

func open(ctx context.Context, engine *mediabox.Engine, source mediabox.Source, wanted string, length time.Duration) (*film, error) {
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
	if f.tracks.Sound, err = choose(probe.Facts.Streams, wanted); err != nil {
		return nil, err
	}
	about := info{Sound: -1, Sounds: []sound{}, Notes: []string{}}
	for _, stream := range probe.Facts.Streams {
		if stream.Kind == mediabox.KindAudio {
			text := fmt.Sprintf("%d: %s, %d channels, %d Hz", stream.Index, stream.Codec, stream.Audio.Channels, stream.Audio.SampleRate)
			about.Sounds = append(about.Sounds, sound{stream.Index, text})
		}
	}
	asked := len(f.tracks.Sound)
	var header bytes.Buffer
	part, report, err := engine.WriteHeader(ctx, source, &header, mediabox.HeaderOptions{Tracks: f.tracks})
	if err != nil {
		return nil, err
	}
	f.header, f.tracks = header.Bytes(), part.Tracks
	log.Printf("Header: %d bytes, %s", header.Len(), cost(report))
	if len(f.tracks.Sound) < asked {
		about.Notes = append(about.Notes, "The sound is missing, because MP4 cannot have it or it starts too late")
	}
	if len(f.tracks.Sound) > 0 {
		about.Sound = f.tracks.Sound[0]
	}

	end := f.keys.Frames[len(f.keys.Frames)-1].Start + time.Second
	if d := probe.Facts.Duration; d != nil {
		end = max(end, *d)
	}
	f.cuts = cuts(f.keys.Frames, part.Start, length, filmEnd(probe.Facts, f.keys.Stream))
	f.playlist = playlist(f.keys.Frames, f.cuts, part.Start, end)
	for _, i := range f.cuts[:len(f.cuts)-1] {
		about.Starts = append(about.Starts, (startOf(f.keys.Frames, part.Start, i) - part.Start).Seconds())
	}
	f.info, err = json.Marshal(about)
	return f, err
}

// choose returns the stream with the sound that the page wants: a number, "first" or "none".
func choose(streams []mediabox.Stream, wanted string) ([]int, error) {
	first := wanted == "first"
	if wanted == "none" {
		return nil, nil
	}
	for _, stream := range streams {
		if stream.Kind == mediabox.KindAudio && (first || wanted == strconv.Itoa(stream.Index)) {
			return []int{stream.Index}, nil
		}
	}
	if first {
		return nil, nil
	}
	return nil, fmt.Errorf("stream %q is no sound", wanted)
}

// filmEnd returns when the film ends, counted from the start of the file as the key frames are.
func filmEnd(facts mediabox.Facts, film int) time.Duration {
	if film >= len(facts.Streams) || facts.Streams[film].End == nil {
		return math.MaxInt64
	}
	return *facts.Streams[film].End
}

// cuts returns the key frames that start a segment, and the number of all key frames. Each
// segment but the last one has at least the given length. An edit list can hide key frames behind the
// end of the film, and a segment that starts there would have no picture. Their time can be a bit in
// front of it, because it is that of decoding.
func cuts(frames []mediabox.KeyFrame, start, length, end time.Duration) []int {
	cuts := []int{0}
	for i, frame := range frames {
		if i > 0 && frame.Start < end-time.Second/2 && frame.Start-startOf(frames, start, cuts[len(cuts)-1]) >= max(length, time.Millisecond) {
			cuts = append(cuts, i)
		}
	}
	return append(cuts, len(frames))
}

// startOf returns when a segment starts that begins with this key frame. The first one has all sound
// before its picture, so it starts with the playlist.
func startOf(frames []mediabox.KeyFrame, start time.Duration, i int) time.Duration {
	if i == 0 {
		return start
	}
	return frames[i].Start
}

func playlist(frames []mediabox.KeyFrame, cuts []int, start, end time.Duration) string {
	var lines strings.Builder
	longest := time.Second
	for i, from := range cuts[:len(cuts)-1] {
		until := end
		if to := cuts[i+1]; to < len(frames) {
			until = frames[to].Start
		}
		length := until - startOf(frames, start, from)
		longest = max(longest, length)
		_, _ = fmt.Fprintf(&lines, "#EXTINF:%.6f,\n%d.m4s\n", length.Seconds(), i)
	}
	// The start is behind the pictures that an edit list hides, because Safari shows them otherwise.
	return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n"+
		"#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n#EXT-X-MAP:URI=\"header.mp4\"\n%s#EXT-X-ENDLIST\n", int64(longest.Round(time.Second).Seconds()), &lines)
}

func (l *library) handler() http.Handler {
	mux := http.NewServeMux()
	fixed := func(pattern, kind, name string) {
		body, err := static.ReadFile(name)
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { answer(w, kind, body, err) })
	}
	fixed("GET /{$}", "text/html; charset=utf-8", "page.html")
	fixed("GET /page.js", "text/javascript; charset=utf-8", "page.js")
	fixed("GET /clicks.js", "text/javascript; charset=utf-8", "clicks.js")
	fixed("GET /gaps.js", "text/javascript; charset=utf-8", "gaps.js")
	mux.HandleFunc("GET /films.json", func(w http.ResponseWriter, _ *http.Request) {
		names := make([]string, len(l.files))
		for i, file := range l.files {
			names[i] = file.name
		}
		body, err := json.Marshal(names)
		answer(w, "application/json", body, err)
	})
	mux.HandleFunc("GET /films/{film}/original", l.original)
	mux.HandleFunc("GET /films/{film}/{sound}/{name}", l.film)
	return mux
}

// number returns which file a request is for, and answers it if there is none.
func (l *library) number(w http.ResponseWriter, r *http.Request) (int, bool) {
	number, err := strconv.Atoi(r.PathValue("film"))
	if err != nil || number < 0 || number >= len(l.files) {
		http.NotFound(w, r)
		return 0, false
	}
	return number, true
}

// original gives the file as it is, to compare what the browser makes of it.
func (l *library) original(w http.ResponseWriter, r *http.Request) {
	number, ok := l.number(w, r)
	if !ok {
		return
	}
	path := l.files[number].path
	file, err := os.Open(path)
	if err != nil {
		answer(w, "", nil, err)
		return
	}
	defer func() { _ = file.Close() }()
	kind := map[string]string{
		".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".mkv": "video/x-matroska", ".webm": "video/webm",
	}[strings.ToLower(filepath.Ext(path))]
	w.Header().Set("Content-Type", cmp.Or(kind, "application/octet-stream"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", time.Time{}, file)
}

func (l *library) film(w http.ResponseWriter, r *http.Request) {
	number, ok := l.number(w, r)
	if !ok {
		return
	}
	f, err := l.open(r.Context(), number, r.PathValue("sound"))
	if err != nil {
		answer(w, "", nil, err)
		return
	}
	switch r.PathValue("name") {
	case "info.json":
		answer(w, "application/json", f.info, nil)
	case "film.m3u8":
		answer(w, "application/vnd.apple.mpegurl", []byte(f.playlist), nil)
	case "header.mp4":
		answer(w, "video/mp4", f.header, nil)
	default:
		f.segment(w, r)
	}
}

func (f *film) segment(w http.ResponseWriter, r *http.Request) {
	number, known := strings.CutSuffix(r.PathValue("name"), ".m4s")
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
		answer(w, "", nil, err)
		return
	}
	log.Printf("Segment %d: %.1f MB, %s, %d packets refused, cut short: %t",
		i, float64(body.Len())/1e6, cost(report), part.Refused, part.Cut)
	answer(w, "video/mp4", body.Bytes(), nil)
}

func cost(r mediabox.Report) string {
	return fmt.Sprintf("%d requests, %.1f MB read, %s", r.Requests, float64(r.ReadBytes)/1e6, r.Total.Round(time.Millisecond))
}

// answer never lets the bytes decide what they are.
func answer(w http.ResponseWriter, kind string, body []byte, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// The browser went away if this fails.
	_, _ = io.Copy(w, bytes.NewReader(body))
}
