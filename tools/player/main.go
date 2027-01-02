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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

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
	l := &library{engine: engine, files: files, length: length, films: make([]entry, len(files))}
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
	films  []entry // by the number of the file
}

// entry is a film that is opened when somebody first asks for it.
type entry struct {
	mu   sync.Mutex
	film *film
}

// open returns a film. One that failed is tried again the next time.
func (l *library) open(ctx context.Context, number int) (*film, error) {
	e := &l.films[number]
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
		e.film, err = open(ctx, l.engine, source, l.length)
	}
	if err != nil {
		_ = file.Close()
		log.Print("It cannot be played: ", err)
	}
	return e.film, err
}

// film is the file, with what all of its playlists share.
type film struct {
	engine   *mediabox.Engine
	source   mediabox.Source
	keys     *mediabox.KeyFrames
	streams  []mediabox.Stream
	segments []segment
	picture  mediabox.TrackCodec
	colours  string // the VIDEO-RANGE, or empty
	sounds   []sound
	rate     float64 // the BANDWIDTH
	info     []byte

	mu    sync.Mutex
	parts map[string]*part
}

// part is what one media playlist has: the picture, one sound, or both.
type part struct {
	tracks mediabox.Tracks
	sound  *mediabox.Stream // if it has nothing else
	header []byte
	start  time.Duration
	codecs []mediabox.TrackCodec
}

// info is what the page has to know about a film.
type info struct {
	Starts []float64 `json:"starts"` // of the segments, in seconds
	Sounds []sound   `json:"sounds"`
	Notes  []string  `json:"notes"`
}

// sound is one that the page can play.
type sound struct {
	Stream   int    `json:"stream"`
	Name     string `json:"name"`  // no other sound of the film has the same
	Codec    string `json:"codec"` // as in TrackCodec, so it can be empty
	language string
	channels int
}

func open(ctx context.Context, engine *mediabox.Engine, source mediabox.Source, length time.Duration) (*film, error) {
	probe, _, err := engine.Probe(ctx, source, mediabox.ProbeOptions{Tags: true})
	if err != nil {
		return nil, err
	}
	f := &film{engine: engine, source: source, streams: probe.Facts.Streams, parts: map[string]*part{}}
	var report mediabox.Report
	if f.keys, report, err = engine.KeyFrames(ctx, source, mediabox.KeyFrameOptions{}); err != nil {
		return nil, err
	}
	frames := f.keys.Frames
	log.Printf("Key frames: %d, %s", len(frames), cost(report))
	if len(frames) == 0 {
		return nil, errors.New("the film has no key frame")
	}
	picture, err := f.part(ctx, "picture")
	if err != nil {
		return nil, err
	}

	var film mediabox.Stream // stays empty if the facts leave it out, as they do after 256 streams
	if f.keys.Stream < len(f.streams) {
		film = f.streams[f.keys.Stream]
	}
	about := info{Sounds: []sound{}, Notes: []string{}}
	for i, stream := range f.streams {
		if stream.Kind != mediabox.KindAudio {
			continue
		}
		name := nameOf(stream, probe.Tags.Streams[i])
		part, err := f.part(ctx, fmt.Sprintf("sound-%d", i))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			about.Notes = append(about.Notes, fmt.Sprintf("Sound %s is left out: %v", name, err))
			continue
		}
		about.Sounds = append(about.Sounds, sound{i, name, part.codecs[0].Codec, stream.Language, stream.Audio.Channels})
	}
	f.sounds, f.picture, f.colours = about.Sounds, picture.codecs[0], coloursOf(film.Video)

	end := frames[len(frames)-1].Start + time.Second
	if d := probe.Facts.Duration; d != nil {
		end = max(end, *d)
	}
	shown := time.Duration(math.MaxInt64) // the end of the last picture
	if film.End != nil {
		shown = *film.End
	}
	f.segments = segments(frames, cuts(frames, picture.start, length, shown), picture.start, end)
	f.rate = bandwidth(frames, f.segments, source.Size, f.streams)
	for _, s := range f.segments {
		about.Starts = append(about.Starts, (s.start - picture.start).Seconds())
	}
	f.info, err = json.Marshal(about)
	return f, err
}

// nameOf describes a sound for the menu and for the playlist. The number makes it unique.
func nameOf(stream mediabox.Stream, tags []mediabox.Tag) string {
	name := fmt.Sprintf("%d: ", stream.Index)
	for _, tag := range tags {
		if strings.EqualFold(tag.Key, "title") && tag.Value != "" {
			name += tag.Value + ", "
		}
	}
	if stream.Language != "" {
		name += stream.Language + ", "
	}
	return safe(fmt.Sprintf("%s%s, %d channels, %d Hz", name, stream.Codec, stream.Audio.Channels, stream.Audio.SampleRate))
}

// safe returns text of the file without what could end a quoted text or a line in a playlist, or begin
// one of its variables.
func safe(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '{' || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
}

// part returns the one with this name: "picture", or "sound-2" for only that stream, or "both-2" for the
// picture with it. Its header is made when it is first needed.
func (f *film) part(ctx context.Context, name string) (*part, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.parts[name]; p != nil {
		return p, nil
	}
	p := &part{}
	tracks := mediabox.Tracks{Film: &f.keys.Stream}
	if name != "picture" {
		kind, number, _ := strings.Cut(name, "-")
		i := slices.IndexFunc(f.streams, func(s mediabox.Stream) bool {
			return s.Kind == mediabox.KindAudio && number == strconv.Itoa(s.Index)
		})
		if i < 0 || kind != "sound" && kind != "both" {
			return nil, fmt.Errorf("the film has no part %q", name)
		}
		tracks.Sound = []int{i}
		if kind == "sound" {
			tracks.NoFilm, p.sound = true, &f.streams[i]
		}
	}
	var header bytes.Buffer
	made, report, err := f.engine.WriteHeader(ctx, f.source, &header, mediabox.HeaderOptions{Tracks: tracks})
	if err != nil {
		return nil, err
	}
	p.tracks, p.header, p.start, p.codecs = made.Tracks, header.Bytes(), made.Start, made.Codecs
	log.Printf("Header of %s: %d bytes, %s", name, header.Len(), cost(report))
	f.parts[name] = p
	return p, nil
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

// segment goes from one key frame up to another one. All playlists of a film have the same.
type segment struct {
	from, to   int // in KeyFrames.Frames
	start, end time.Duration
}

func segments(frames []mediabox.KeyFrame, cuts []int, start, end time.Duration) []segment {
	var list []segment
	for i, from := range cuts[:len(cuts)-1] {
		s := segment{from, cuts[i+1], startOf(frames, start, from), end}
		if s.to < len(frames) {
			s.end = frames[s.to].Start
		}
		list = append(list, s)
	}
	return list
}

// without says that a segment of a sound has nothing, because the sound begins later or has ended. There is
// no sound if the segment has the picture, which is never missing.
func (s segment) without(sound *mediabox.Stream) bool {
	return sound != nil && (sound.Start != nil && s.end <= *sound.Start || sound.End != nil && s.start >= *sound.End)
}

// playlist lists the segments of a part. The sound is that of a part with nothing else.
func playlist(segments []segment, sound *mediabox.Stream) string {
	var lines strings.Builder
	longest := time.Second
	for i, s := range segments {
		length := s.end - s.start
		longest = max(longest, length)
		if s.without(sound) {
			lines.WriteString("#EXT-X-GAP\n")
		}
		_, _ = fmt.Fprintf(&lines, "#EXTINF:%.6f,\n%d.m4s\n", length.Seconds(), i)
	}
	// The start is behind the pictures that an edit list hides, because Safari shows them otherwise.
	return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:VOD\n"+
		"#EXT-X-START:TIME-OFFSET=0.01,PRECISE=YES\n#EXT-X-MAP:URI=\"header.mp4\"\n%s#EXT-X-ENDLIST\n", int64(longest.Round(time.Second).Seconds()), &lines)
}

// bandwidth returns bits per second that should be enough for each segment, before any of them is made. The
// pictures are between the places of two key frames in the file, mostly with all sounds. If a place is not
// known, it counts the whole file. Sound can also be stored elsewhere, so it adds the one that would need
// the most if it were not compressed.
func bandwidth(frames []mediabox.KeyFrame, segments []segment, size int64, streams []mediabox.Stream) float64 {
	var film, sound float64
	for _, s := range segments {
		from, to := frames[s.from].Position, size
		if s.to < len(frames) {
			to = frames[s.to].Position
		}
		if from < 0 || to <= from {
			from, to = 0, size
		}
		film = max(film, float64(to-from)*8/max(s.end-s.start, time.Millisecond).Seconds())
	}
	for _, stream := range streams {
		if stream.Audio != nil {
			sound = max(sound, float64(stream.Audio.SampleRate)*float64(stream.Audio.Channels)*32)
		}
	}
	return film + sound
}

// variants lists the picture, and sounds to choose from. The numbers are those of their streams, such as
// "2,1", and the first one is the default. Without numbers, it has all sounds. They are one group, also if their
// codecs differ, so a player that does not know one of these can refuse the whole film. The page leaves out
// such a sound.
func (f *film) variants(numbers string) (string, error) {
	sounds := f.sounds
	if numbers != "" {
		sounds = nil
		for number := range strings.SplitSeq(numbers, ",") {
			i := slices.IndexFunc(f.sounds, func(s sound) bool { return strconv.Itoa(s.Stream) == number })
			if i < 0 || slices.Contains(sounds, f.sounds[i]) {
				return "", errors.New("the numbers are not those of different sounds")
			}
			sounds = append(sounds, f.sounds[i])
		}
	}
	list := "#EXTM3U\n#EXT-X-VERSION:7\n"
	codecs, languages := []string{f.picture.Codec}, []string{}
	for i, s := range sounds {
		first, chosen := "NO", "NO" // a player can choose the first one of each language by itself
		if i == 0 {
			first = "YES"
		}
		if !slices.Contains(languages, s.language) {
			chosen = "YES"
			languages = append(languages, s.language)
		}
		list += fmt.Sprintf("#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"sounds\",NAME=\"%s\",DEFAULT=%s,AUTOSELECT=%s", s.Name, first, chosen)
		if s.language != "" {
			list += fmt.Sprintf(",LANGUAGE=\"%s\"", s.language)
		}
		if s.channels > 0 {
			list += fmt.Sprintf(",CHANNELS=\"%d\"", s.channels)
		}
		list += fmt.Sprintf(",URI=\"sound-%d/list.m3u8\"\n", s.Stream)
		if !slices.Contains(codecs, s.Codec) {
			codecs = append(codecs, s.Codec)
		}
	}
	list += fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%.0f", f.rate)
	// If one of the codecs has no name, the attribute would be wrong, and it may be missing.
	if !slices.Contains(codecs, "") {
		list += fmt.Sprintf(",CODECS=\"%s\"", strings.Join(codecs, ","))
		if f.picture.Supplemental != "" {
			list += fmt.Sprintf(",SUPPLEMENTAL-CODECS=\"%s\"", f.picture.Supplemental)
		}
	}
	if f.colours != "" {
		list += ",VIDEO-RANGE=" + f.colours
	}
	if len(sounds) > 0 {
		list += ",AUDIO=\"sounds\""
	}
	return list + "\npicture/list.m3u8\n", nil
}

// coloursOf returns the VIDEO-RANGE of HDR, which a player needs to know before it has the pictures.
func coloursOf(video *mediabox.Video) string {
	switch {
	case video == nil:
		return ""
	case video.Transfer == "arib-std-b67":
		return "HLG"
	case video.Transfer == "smpte2084", video.DolbyVision != nil && video.DolbyVision.Profile == 5:
		return "PQ"
	}
	return ""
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
	mux.HandleFunc("GET /films/{film}/{name}", l.film)
	mux.HandleFunc("GET /films/{film}/{part}/{name}", l.part)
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

// opened returns the film of a request, and answers it if there is none.
func (l *library) opened(w http.ResponseWriter, r *http.Request) (*film, bool) {
	number, ok := l.number(w, r)
	if !ok {
		return nil, false
	}
	f, err := l.open(r.Context(), number)
	if err != nil {
		answer(w, "", nil, err)
	}
	return f, err == nil
}

func (l *library) film(w http.ResponseWriter, r *http.Request) {
	f, ok := l.opened(w, r)
	if !ok {
		return
	}
	switch r.PathValue("name") {
	case "info.json":
		answer(w, "application/json", f.info, nil)
	case "film.m3u8":
		list, err := f.variants(r.FormValue("sounds"))
		answer(w, "application/vnd.apple.mpegurl", []byte(list), err)
	default:
		http.NotFound(w, r)
	}
}

func (l *library) part(w http.ResponseWriter, r *http.Request) {
	f, ok := l.opened(w, r)
	if !ok {
		return
	}
	p, err := f.part(r.Context(), r.PathValue("part"))
	if err != nil {
		answer(w, "", nil, err)
		return
	}
	switch r.PathValue("name") {
	case "list.m3u8":
		answer(w, "application/vnd.apple.mpegurl", []byte(playlist(f.segments, p.sound)), nil)
	case "header.mp4":
		answer(w, "video/mp4", p.header, nil)
	default:
		f.segment(w, r, p)
	}
}

func (f *film) segment(w http.ResponseWriter, r *http.Request, p *part) {
	number, known := strings.CutSuffix(r.PathValue("name"), ".m4s")
	i, err := strconv.Atoi(number)
	if !known || err != nil || i < 0 || i >= len(f.segments) {
		http.NotFound(w, r)
		return
	}
	if f.segments[i].without(p.sound) { // only the page asks for it, when it looks for gaps
		answer(w, "video/mp4", nil, nil)
		return
	}
	// The whole segment is kept, because only its end says that it can be used.
	var body bytes.Buffer
	part, report, err := f.engine.WriteSegment(r.Context(), f.source, &body, mediabox.SegmentOptions{
		Tracks: p.tracks, Keys: f.keys, From: f.segments[i].from, To: f.segments[i].to,
	})
	name := fmt.Sprintf("Segment %d of %s", i, r.PathValue("part"))
	if err != nil {
		log.Printf("%s: %v", name, err)
		answer(w, "", nil, err)
		return
	}
	log.Printf("%s: %.1f MB, %s, %d packets refused, cut short: %t, empty: %t",
		name, float64(body.Len())/1e6, cost(report), part.Refused, part.Cut, part.Empty)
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
