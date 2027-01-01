// Package mediabox reads the technical facts of media files with FFmpeg, in
// isolation.
//
// FFmpeg is compiled to WebAssembly. An Engine runs it either in a native
// process that was made from the same module, or inside the caller's process
// with wazero. Both give the same results and have the same limits. The code
// that reads a file can only ask for bytes of that file and return records,
// which are checked. It gets no file name, and has no access to files, the
// network, the environment or the clock.
//
// The module and the native programs are not in this package. The command
// github.com/jimeh/mediabox/cmd/fetch writes them into a package of the caller,
// who passes them in Config.Files.
package mediabox

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"sync"

	"github.com/jimeh/mediabox/internal/embedded"
	"github.com/jimeh/mediabox/internal/wire"
)

// factsVersion is Version.Facts. It has to grow with every change that can give
// other facts for the same file.
const factsVersion = 2

// Backend is the way in which the module runs.
type Backend int

const (
	// Auto uses Native, or Wazero if the native program cannot be unpacked or
	// started on this system.
	Auto Backend = iota
	// Native runs each job in a process of its own. A fault that breaks out of
	// the module, or too much memory, only ends that process.
	Native
	// Wazero runs the module inside the caller's process. It is slower, above all
	// in New, which compiles the module.
	Wazero
)

// String returns "auto", "native" or "wazero".
func (b Backend) String() string {
	switch b {
	case Auto:
		return "auto"
	case Native:
		return "native"
	case Wazero:
		return "wazero"
	}
	return "unknown"
}

// Config is the configuration of an Engine. It needs Files, or a Program instead.
// The zero value of everything else is a good default.
type Config struct {
	// Files has the module and the native program for this platform, as
	// github.com/jimeh/mediabox/cmd/fetch writes them. Both are compared with the
	// checksums of this version of mediabox. Without the program, Auto uses Wazero.
	// Files has to stay readable until Close, also by several goroutines at the
	// same time, because the native program can be written again. A run can wait for
	// that, so an embed.FS is best. It is not read if Program is set.
	Files fs.FS
	// Backend is Auto by default.
	Backend Backend
	// ProgramDir keeps the unpacked native program where the system cannot run it
	// from memory, which only Linux can. It is made if it is missing. A program
	// that is already there is used again after its content was checked. Only
	// users who may run code as the caller should be able to write there.
	// If it is empty, a private temporary folder is used, which Close removes.
	ProgramDir string
	// Program is the path of a native program to run instead of the one in Files,
	// such as one built with a changed FFmpeg. It is trusted. Auto does not fall
	// back to Wazero then, and Wazero cannot be combined with it. The texts of
	// warnings are not compared with the module, which this package does not know,
	// so a module that a file took over could put text of the file there.
	Program string
}

// Engine runs jobs. Its methods can be called at the same time. The caller
// decides how many runs that are.
//
// With Native, each run has a process of its own with up to Limits.Memory and a
// little more, and the caller's process only keeps what is read and returned. With
// Wazero, all of it is memory of the caller's process, and a run can need more
// than Limits.Memory: up to twice as much while the memory grows and is copied,
// and about 160 MiB more if a file makes the module call itself for ever. The
// garbage collector frees it later.
type Engine struct {
	backend  Backend
	fallback error
	version  Version
	// pages is the memory that the module starts with.
	pages uint32
	known func(string) bool // see warnings
	// runner is used by every run, and closed after the last one.
	runner runner

	// mu guards closed and active. A run is only added while closed is false, and
	// Close waits for runs after it has set closed, so the runner is not closed
	// while a run uses it.
	mu     sync.Mutex
	closed bool
	active map[*run]struct{}
	idle   sync.WaitGroup
	shut   func() error
}

// runner runs the module once for a run, and ends the run.
type runner interface {
	do(r *run, start wire.Start)
	close() error
}

// ready is a runner that works, and what it said about itself.
type ready struct {
	runner  runner
	backend Backend
	version Version
	pages   uint32
	known   func(string) bool
}

// New prepares the module or the native program, and starts it once to see that
// it works. The context is only for that.
func New(ctx context.Context, config Config) (*Engine, error) {
	return newEngine(ctx, config, builtFiles{module: embedded.Module(config.Files), program: embedded.Program(config.Files)})
}

// builtFile is the module or a native program.
type builtFile interface {
	Sum() ([32]byte, error)
	Check() error
	Load() ([]byte, error)
}

type builtFiles struct{ module, program builtFile }

// ffmpeg is the version in the module of this version.
const ffmpeg = "9.1"

func newEngine(ctx context.Context, config Config, files builtFiles) (*Engine, error) {
	switch config.Backend {
	case Auto, Native:
	case Wazero:
		if config.Program != "" {
			return nil, errors.New("mediabox: Wazero cannot run Config.Program")
		}
	default:
		return nil, errors.New("mediabox: unknown backend")
	}
	var fallback error
	if config.Backend != Wazero {
		got, err := newNative(ctx, config, files)
		if err == nil {
			return got.engine(nil), nil
		}
		if config.Backend == Native || config.Program != "" || !unavailable(err) {
			return nil, err
		}
		fallback = err
	}
	got, err := newWazero(ctx, files.module)
	if err != nil {
		if fallback != nil && !errors.Is(fallback, embedded.ErrMissing) {
			err = &Error{
				Reason: ReasonStart, detail: "neither the native program nor wazero works here",
				cause: errors.Join(fallback, err),
			}
		}
		return nil, err
	}
	return got.engine(fallback), nil
}

// unavailable says if the native program could not be started on this system.
// Everything else, such as a damaged file, is an error that a fallback would
// hide.
func unavailable(err error) bool {
	if errors.Is(err, embedded.ErrDamaged) {
		return false
	}
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	// The run that only starts the program has the default limits.
	return e.Reason == ReasonStart || e.Reason == ReasonCrash || e.Reason == ReasonWork
}

// loadError is the error for a built file that Load did not return.
func loadError(err error) error {
	detail := "a file in Config.Files cannot be read"
	if errors.Is(err, embedded.ErrMissing) {
		detail = "Config.Files has no built files for this version and platform, get them with cmd/fetch"
	} else if errors.Is(err, embedded.ErrDamaged) {
		detail = "a file in Config.Files is damaged or of another version, get it again with cmd/fetch"
	}
	return &Error{Reason: ReasonStart, detail: detail, cause: err}
}

func (g ready) engine(fallback error) *Engine {
	e := &Engine{
		backend: g.backend, fallback: fallback, version: g.version, pages: g.pages, known: g.known,
		runner: g.runner, active: map[*run]struct{}{},
	}
	e.shut = sync.OnceValue(func() error {
		e.mu.Lock()
		e.closed = true
		for r := range e.active {
			r.end(ReasonClosed, "", nil)
		}
		e.mu.Unlock()
		e.idle.Wait()
		if err := e.runner.close(); err != nil {
			return &closeError{cause: err}
		}
		return nil
	})
	return e
}

func newVersion(ffmpeg string, module [32]byte) Version {
	return Version{FFmpeg: ffmpeg, ModuleSHA256: hex.EncodeToString(module[:]), Facts: factsVersion}
}

// Backend returns Native or Wazero, and never Auto.
func (e *Engine) Backend() Backend { return e.backend }

// FallbackReason returns why Auto did not use the native program, or nil if it
// did or if Auto was not asked for.
func (e *Engine) FallbackReason() error { return e.fallback }

// Version returns which code reads the files.
func (e *Engine) Version() Version { return e.version }

// Close ends all runs with ReasonClosed and waits for them, then frees what the
// engine uses. It does not wait for a Source.ReadAt that does not return. It can
// be called more than once. The text of its error has no path, but the error that
// it wraps can have one.
func (e *Engine) Close() error { return e.shut() }

// ProbeOptions are the options of Engine.Probe.
type ProbeOptions struct {
	// Limits are those of DefaultLimits where they are zero.
	Limits Limits
	// Tags asks for the text that people wrote into the file.
	Tags bool
	// CodecHeaders asks for the header of each stream's codec as raw bytes, up to
	// 2 MiB in all. They count for Limits.Output. A Config.Program that was built
	// before this option existed fails with ReasonProtocol.
	CodecHeaders bool
}

// Probe reads the facts of a file. The error is an *Error, unless an argument is
// wrong, and then the Probe is nil. The Report is always set.
func (e *Engine) Probe(ctx context.Context, source Source, options ProbeOptions) (*Probe, Report, error) {
	var flags uint8
	if options.Tags {
		flags |= wire.FlagTags
	}
	if options.CodecHeaders {
		flags |= wire.FlagCodecHeaders
	}
	records := newRecords(wire.JobProbe, flags)
	report, err := e.do(ctx, source, options.Limits, DefaultLimits(), records)
	if err != nil {
		return nil, report, err
	}
	return &Probe{Facts: records.facts, Tags: records.tags, CodecHeaders: records.codecHeaders}, report, nil
}

// PacketOptions are the options of Engine.Packets.
type PacketOptions struct {
	// Limits are those of DefaultLimits where they are zero.
	Limits Limits
}

// Packets lists all packets of a file, without their content. For that it reads
// the whole file, so for all but small files the caller has to set higher
// limits: ReadBytes above the size of the file, enough Requests, of which each
// reads at most 256 KiB and often less, and an Output of about 50 bytes for each
// packet. The list needs about 60 bytes of the caller's memory for each packet.
//
// The error is an *Error, unless an argument is wrong. If a limit or a deadline
// ended the run, or the file is damaged or cut off, the packets so far are returned
// together with the error. Otherwise they are nil if there is an error. The Report
// is always set.
//
// The module first reads a part of the file to recognize its streams. After that, it
// returns the packets that it has before each request for more of the file, and
// after every 128 of them. So if a time or Memory ends the run while the module
// computes, only packets since the last request can be missing, and if Output does,
// at most 128.
func (e *Engine) Packets(ctx context.Context, source Source, options PacketOptions) (*Packets, Report, error) {
	records := newRecords(wire.JobPackets, 0)
	report, err := e.do(ctx, source, options.Limits, DefaultLimits(), records)
	if err != nil && !keepsList(report.Reason) {
		return nil, report, err
	}
	return &records.packets, report, err
}

// keepsList says if a list so far is returned after a run that ended for this
// reason, because a limit ended it or the file is damaged.
func keepsList(reason Reason) bool {
	switch reason {
	case ReasonTime, ReasonWork, ReasonMemory, ReasonBytes, ReasonRequests, ReasonOutput, ReasonInvalid:
		return true
	case ReasonCanceled, ReasonStorage, ReasonWriter, ReasonOutside, ReasonNoStream, ReasonUnsupported, ReasonFailed,
		ReasonTrap, ReasonCrash, ReasonProtocol, ReasonStart, ReasonClosed:
	}
	return false
}

// report returns the Report of a run that did not start.
func (e *Engine) report(limits Limits) Report {
	return Report{Version: e.version, Backend: e.backend, Limits: limits, PeakMemory: -1}
}

// do runs the job of records. The limits are those of defaults where they are zero.
func (e *Engine) do(ctx context.Context, source Source, limits, defaults Limits, records *records) (Report, error) {
	report := e.report(limits)
	if source.ReadAt == nil {
		return report, errors.New("mediabox: Source.ReadAt is nil")
	}
	if source.Size < 0 {
		return report, errors.New("mediabox: Source.Size is negative")
	}
	limits, err := limits.complete(e.pages, defaults)
	if err != nil {
		return report, err
	}
	start := wire.Start{
		Version: wire.Version, Job: records.job, Flags: records.flags, MaxPages: uint32(limits.Memory / wire.PageSize),
		Size: source.Size, Extension: source.extension(), ReadBytes: limits.ReadBytes, Requests: limits.Requests,
		Parameters: records.parameters,
	}

	r := newRun(ctx, source, limits, records, e.known)
	r.callerDone()
	if e.enter(r) {
		if r.over() == nil {
			e.runner.do(r, start)
		}
		e.leave(r)
	} else {
		r.end(ReasonClosed, "", nil)
	}
	r.fill(&report)
	return report, r.over()
}

func (e *Engine) enter(r *run) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false
	}
	e.active[r] = struct{}{}
	e.idle.Add(1)
	return true
}

func (e *Engine) leave(r *run) {
	e.mu.Lock()
	delete(e.active, r)
	e.mu.Unlock()
	e.idle.Done()
}
