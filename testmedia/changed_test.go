package testmedia

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jimeh/mediabox"
)

// Files with random changes never break out of the module or of their limits.
// Each one is made from the seed and its number, so the same seed gives the same
// files. Those that find something are written to the folder MEDIABOX_FOUND.
func TestChangedFiles(t *testing.T) {
	var originals []original
	for _, m := range media(t, "files", "long", "segments") {
		if m.size < 20<<20 {
			originals = append(originals, original{name: m.name, data: ends([]byte(read(t, m.path)))})
		}
	}
	if len(originals) == 0 {
		t.Skip("there is no file that is small enough")
	}
	engine(t, mediabox.Native)
	length, err := time.ParseDuration(cmp.Or(os.Getenv("MEDIABOX_CHANGE_TIME"), "30s"))
	if err != nil {
		t.Fatal(err)
	}
	seed := uint64(time.Now().UnixNano())
	if text := os.Getenv("MEDIABOX_CHANGE_SEED"); text != "" {
		if seed, err = strconv.ParseUint(text, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("MEDIABOX_CHANGE_SEED=%d", seed)

	c := changes{T: t, originals: originals, seed: seed, reasons: map[mediabox.Reason]int{}, seen: map[string]bool{}}
	end := time.Now().Add(length)
	var workers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		workers.Go(func() {
			for time.Now().Before(end) {
				c.try(c.last.Add(1))
			}
		})
	}
	workers.Wait()
	t.Logf("%d files ended with these reasons: %v", c.last.Load(), c.reasons)
}

// One wrong size of a packet does not lose the facts of the whole file.
//
// FFmpeg keeps the size in 30 bits with a sign, and says "not enough memory" for
// one that is negative.
func TestWrongPacketSize(t *testing.T) {
	data := []byte(read(t, find(t, "long", "fragments-start-late.mp4").path))
	const head = 16 // the name, flags, number and offset, and then only sizes
	run := bytes.Index(data, []byte("trun\x00\x00\x02\x01"))
	if run < 0 {
		t.Fatal("no fragment has only sizes")
	}
	data[run+head+20*4] = 0xff
	source := mediabox.FromReaderAt(bytes.NewReader(data), int64(len(data)))
	source.Extension = ".mp4"
	found, report, err := engine(t, mediabox.Native).Probe(t.Context(), source, mediabox.ProbeOptions{})
	if err != nil {
		t.Fatalf("%v, %+v", err, report)
	}
	if len(found.Facts.Streams) != 2 || found.Facts.ReadToEnd {
		t.Errorf("got %+v", found.Facts)
	}
	want := "A packet is damaged or too large for the memory, so some facts are unknown"
	if !slices.ContainsFunc(report.Warnings, func(w mediabox.Warning) bool { return w.Template == want }) {
		t.Errorf("the warning is missing: %+v", report.Warnings)
	}
}

type changes struct {
	*testing.T
	originals []original
	seed      uint64
	last      atomic.Uint64

	mu      sync.Mutex
	reasons map[mediabox.Reason]int
	seen    map[string]bool // a reason with a job and an original
}

type original struct {
	name string
	data []byte
}

// ends returns both ends of a file, where the headers are.
func ends(data []byte) []byte {
	const head, tail = 2 << 20, 1 << 20
	if len(data) <= head+tail {
		return data
	}
	return append(data[:head:head], data[len(data)-tail:]...)
}

// try reads the changed file with this number.
func (c *changes) try(number uint64) {
	random := rand.New(rand.NewPCG(c.seed, number))
	from := c.originals[random.IntN(len(c.originals))]
	data := change(random, from.data)
	source := mediabox.FromReaderAt(bytes.NewReader(data), int64(len(data)))
	source.Extension = filepath.Ext(from.name)

	e := engine(c, mediabox.Native)
	limits := mediabox.Limits{Work: 10 * time.Second}
	job := "probe"
	var report mediabox.Report
	var err error
	var options mediabox.SegmentOptions
	if number%6 == 3 {
		options = someSegment(c, e, random, source, limits) // in a run of its own
	}
	start := time.Now()
	switch number % 6 {
	case 0:
		job = "packets"
		_, report, err = e.Packets(c.Context(), source, mediabox.PacketOptions{Limits: limits})
	case 1:
		job = "keyframes"
		_, report, err = e.KeyFrames(c.Context(), source, mediabox.KeyFrameOptions{Limits: limits})
	case 2:
		job = "header"
		_, report, err = e.WriteHeader(c.Context(), source, io.Discard, mediabox.HeaderOptions{Limits: limits, Tracks: everySound})
	case 3:
		job = "segment"
		_, report, err = e.WriteSegment(c.Context(), source, io.Discard, options)
	default:
		_, report, err = e.Probe(c.Context(), source, mediabox.ProbeOptions{Limits: limits, Tags: true, CodecHeaders: true})
	}
	took := time.Since(start)

	// A trap is a fault of FFmpeg, which the module is there for.
	trap := report.Reason == mediabox.ReasonTrap
	wrong := exceeded(report, took) || !acceptable(report.Reason) && !trap
	kind := fmt.Sprintf("%s-%s-%s", cmp.Or(report.Reason, "exceeded"), job, from.name)
	c.mu.Lock()
	c.reasons[report.Reason]++
	first := !c.seen[kind]
	c.seen[kind] = true
	c.mu.Unlock()

	ordinary := []mediabox.Reason{"", mediabox.ReasonInvalid, mediabox.ReasonNoStream, mediabox.ReasonUnsupported, mediabox.ReasonFailed}
	// One file is enough for each place where a limit works as it should.
	if !wrong && !trap && (slices.Contains(ordinary, report.Reason) || !first) {
		return
	}
	name := fmt.Sprintf("%d-%d-%s", c.seed, number, kind)
	if folder := os.Getenv("MEDIABOX_FOUND"); folder != "" {
		if err := os.WriteFile(filepath.Join(folder, name), data, 0o644); err != nil {
			c.Error(err)
		}
	}
	c.Logf("%s: after %v, %+v", name, took, report)
	if wrong {
		c.Errorf("%s ended with %v, or exceeded a limit", name, err)
	}
}

// change returns a copy with a few random changes, mostly where the headers are.
func change(random *rand.Rand, data []byte) []byte {
	data = bytes.Clone(data)
	for range 1 + random.IntN(12) {
		zone := 4 << 10
		if random.IntN(3) == 0 {
			zone = 256 << 10
		}
		at := random.IntN(min(zone, len(data)))
		if random.IntN(4) == 0 {
			at = len(data) - 1 - at
		}
		switch random.IntN(5) {
		case 0:
			data[at] = 0xff
		case 1:
			data[at] = 0
		case 2:
			data[at] ^= 1 << random.IntN(8)
		case 3: // a large number
			copy(data[at:], "\x7f\xff\xff\xff")
		case 4: // something from another place
			length := min(1+random.IntN(64), len(data)-at)
			from := random.IntN(len(data) - length + 1)
			copy(data[at:at+length], data[from:])
		}
	}
	if random.IntN(6) == 0 {
		data = data[:1+random.IntN(len(data))]
	}
	return data
}
