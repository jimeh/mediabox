// Command mediabox prints the technical facts of a media file, or lists its
// packets. FFmpeg reads the file in isolation, as the package mediabox describes.
//
// docs/cli.md in the repository describes the command and its JSON. "go install"
// builds a program without the module and the native program, which are not in
// Git. The releases on GitHub have complete ones.
package main

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/jimeh/mediabox"
	"github.com/jimeh/mediabox/internal/embedded"
)

// version is set by the linker. It is empty in a development version.
var version string

// built has the module and the native program, if a build has added them to this
// folder with an overlay.
//
//go:embed files
var built embed.FS

const releases = "https://github.com/jimeh/mediabox/releases"

func main() {
	files, err := fs.Sub(built, "files")
	if err != nil {
		panic(err) // The path is not valid, whatever is in the folder.
	}
	signals := make(chan os.Signal, 1)
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		// nohup and shells ignore some for a program that has to go on.
		if !signal.Ignored(s) {
			signal.Notify(signals, s)
		}
	}
	ctx := interruptible(signals, func() { signal.Stop(signals) })
	c := command{version: ownVersion(), files: files, open: open}
	os.Exit(c.main(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// ownVersion returns the version of a release, or what Go knows about any other
// build.
func ownVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "development"
	}
	return "development " + info.Main.Version
}

// interrupt is the cause of a context that a signal has canceled.
type interrupt struct{ signal os.Signal }

func (i interrupt) Error() string { return "interrupted by a signal" }

// code returns the exit code that shells use for a program that the signal ended.
func (i interrupt) code() int {
	switch i.signal {
	case syscall.SIGHUP:
		return 129
	case syscall.SIGINT:
		return 130
	case syscall.SIGTERM:
		return 143
	}
	return 1
}

// interruptible returns a context that ends with the first signal. It calls
// restore before, so that a second signal ends the program at once.
func interruptible(signals <-chan os.Signal, restore func()) context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		first := <-signals
		restore()
		cancel(interrupt{first})
	}()
	return ctx
}

// command is the program without its process.
type command struct {
	version string
	files   fs.FS // for mediabox.Config
	open    func(name string) (io.ReaderAt, int64, error)
}

// main returns the exit code.
func (c command) main(ctx context.Context, arguments []string, out, messages io.Writer) int {
	// There is nobody to tell if the messages cannot be written.
	say := func(format string, values ...any) { _, _ = fmt.Fprintf(messages, "mediabox: "+format+"\n", values...) }

	o, err := parse(arguments)
	var r result
	if err == nil && o.text == "" && !o.version {
		r, err = c.run(ctx, o)
	}
	if err != nil {
		say("%s\nSee: %s --help", err, strings.TrimSpace("mediabox "+o.command))
		return 2
	}

	name := clean(o.file)
	for _, note := range r.notes {
		say("%s: %s", name, note)
	}
	code := 0
	if r.failure != nil {
		say("%s: %s", name, r.failure.Message)
		code = 1
		var i interrupt
		if r.failure.Reason == string(mediabox.ReasonCanceled) && errors.As(context.Cause(ctx), &i) {
			code = i.code()
		}
	}

	switch {
	case o.version:
		_, err = io.WriteString(out, c.about())
	case o.text != "":
		_, err = io.WriteString(out, o.text)
	case o.command == packets:
		err = writePackets(out, r, c.version)
	case o.json:
		err = writeProbe(out, r, c.version)
	case r.probe != nil:
		err = writeSummary(out, r)
	}
	if err != nil {
		text := "standard output cannot be written"
		if system := systemText(err); system != "" {
			text += ": " + system
		}
		if o.file != "" {
			text = name + ": " + text
		}
		say("%s", text)
		return 1
	}
	return code
}

// about returns the text of --version.
func (c command) about() string {
	text := "mediabox " + c.version + "\n"
	if _, err := fs.Stat(c.files, embedded.ModulePath); err != nil {
		return text + "Without the built files, so it only works with --program. Complete programs are at\n" + releases + "\n"
	}
	release := embedded.Release()
	return text + "With the built files of the release " + release + ".\n" +
		"They contain FFmpeg, which is under the LGPL 2.1 or later. Its source is at\n" + releases + "/tag/" + release + "\n"
}

// result is what is known at the end of a run.
type result struct {
	// failure is nil if the run gave a whole result.
	failure *failure
	// probe or packets are set if the run gave that, or a part of the packets.
	probe   *mediabox.Probe
	packets *mediabox.Packets
	// report is nil if no run started.
	report *mediabox.Report
	// notes are messages that are not errors.
	notes []string
}

// run does the job. The engine is closed when it returns, so whatever happens to
// the output later cannot leave a file behind. The error means that the arguments
// are wrong.
func (c command) run(ctx context.Context, o options) (result, error) {
	// The file stays open until the program ends. A read that hangs can outlive the
	// run, and Close would wait for it.
	file, size, err := c.open(o.file)
	if err != nil {
		return result{failure: openFailure(err)}, nil
	}
	source := mediabox.FromReaderAt(file, size)
	source.Extension = filepath.Ext(o.file)

	config := o.config
	config.Files = c.files
	engine, err := mediabox.New(ctx, config)
	if err != nil {
		return result{failure: startFailure(err)}, nil
	}
	var r result
	if err := engine.FallbackReason(); err != nil {
		r.notes = append(r.notes, "using the slower wazero, because "+startFailure(err).Message)
	}
	var report mediabox.Report
	if o.command == packets {
		limits := override(packetLimits(size), o.limits)
		r.packets, report, err = engine.Packets(ctx, source, mediabox.PacketOptions{Limits: limits})
	} else {
		r.probe, report, err = engine.Probe(ctx, source, mediabox.ProbeOptions{Limits: o.limits, Tags: o.tags})
	}
	r.report = &report
	if err := engine.Close(); err != nil {
		r.notes = append(r.notes, libraryText(err))
	}
	if err == nil {
		return r, nil
	}
	var known *mediabox.Error
	if !errors.As(err, &known) {
		// It only refuses limits like this, because the source is right.
		return r, errors.New("--limit: " + libraryText(err))
	}
	r.failure = runFailure(known, report)
	return r, nil
}

// reasonOpen is not a reason of the library, which never opens the file.
const reasonOpen = "open"

func openFailure(err error) *failure {
	message := "it cannot be opened"
	if text := systemText(err); text != "" {
		message += ": " + text
	} else if errors.Is(err, errFolder) || errors.Is(err, errIrregular) {
		message = err.Error()
	}
	return &failure{Reason: reasonOpen, Message: message}
}

func startFailure(err error) *failure {
	f := &failure{Reason: string(mediabox.ReasonStart), Message: libraryText(err)}
	var known *mediabox.Error
	if errors.As(err, &known) {
		f.Reason = string(known.Reason)
	}
	// The library speaks to a programmer here.
	if errors.Is(err, embedded.ErrDamaged) {
		f.Message = "the built files in this program are damaged or of another version"
	} else if errors.Is(err, embedded.ErrMissing) {
		f.Message = "this program was built without the files that it needs here, " +
			"get a complete one from " + releases + " or build it with: mise run build:program"
	}
	return f
}

func runFailure(err *mediabox.Error, report mediabox.Report) *failure {
	f := &failure{Reason: string(err.Reason), Message: libraryText(err), FFmpegCode: optional(report.FFmpegCode)}
	if err.Reason == mediabox.ReasonStorage {
		if text := systemText(err); text != "" {
			f.Message += ": " + text
		}
	}
	if value := limitValue(report.Limits, f.Reason); value != "" {
		f.Message += fmt.Sprintf(", which was %s: raise it with --limit %s=VALUE", value, f.Reason)
	}
	return f
}

// libraryText returns the text of an error of mediabox, which has no path and
// nothing from the file.
func libraryText(err error) string { return strings.TrimPrefix(err.Error(), "mediabox: ") }

// systemText returns what the system said about a file, without its path, or
// nothing if the error is not from there.
func systemText(err error) string {
	var failed *fs.PathError
	if !errors.As(err, &failed) {
		return ""
	}
	return clean(failed.Err.Error())
}

// override returns the limits, with those that are not zero in wanted instead.
func override(limits, wanted mediabox.Limits) mediabox.Limits {
	return mediabox.Limits{
		Memory:    cmp.Or(wanted.Memory, limits.Memory),
		ReadBytes: cmp.Or(wanted.ReadBytes, limits.ReadBytes),
		Requests:  cmp.Or(wanted.Requests, limits.Requests),
		Output:    cmp.Or(wanted.Output, limits.Output),
		Work:      cmp.Or(wanted.Work, limits.Work),
		Total:     cmp.Or(wanted.Total, limits.Total),
	}
}
