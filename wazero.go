package mediabox

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/jimeh/mediabox/internal/wire"
)

// wazeroRunner makes an instance of the module for each run.
type wazeroRunner struct {
	runtime wazero.Runtime
	module  wazero.CompiledModule
}

// runKey is the key of the *run in the context of a call.
type runKey struct{}

func (w *wazeroRunner) close() error { return w.runtime.Close(context.Background()) }

// newWazero compiles the module and makes an instance of it once.
func newWazero(ctx context.Context, file builtFile) (ready, error) {
	binary, err := file.Load()
	if err != nil {
		return ready{}, loadError(err)
	}
	sum, err := file.Sum()
	if err != nil {
		return ready{}, loadError(err)
	}
	w, err := compile(ctx, binary)
	if err != nil {
		return ready{}, &Error{Reason: ReasonStart, detail: "wazero cannot compile the module on this system", cause: err}
	}
	pages, err := w.check(ctx)
	if err != nil {
		return ready{}, &Error{
			Reason: ReasonStart, detail: "wazero cannot start the module", cause: errors.Join(err, w.close()),
		}
	}
	// Compiling takes seconds and cannot be interrupted.
	if err := ctx.Err(); err != nil {
		return ready{}, &Error{Reason: contextReason(err), cause: errors.Join(err, w.close())}
	}
	return ready{
		runner: w, backend: Wazero, version: newVersion(ffmpeg, sum), pages: pages, known: knownText(file),
	}, nil
}

// newRuntime is held while wazero makes a runtime, because that writes to a
// variable of the package without a lock.
var newRuntime sync.Mutex

// compile makes machine code of the module. wazero panics where the system does
// not allow that.
func compile(ctx context.Context, binary []byte) (w *wazeroRunner, err error) {
	defer func() {
		if problem := recover(); problem != nil {
			w, err = nil, errors.New("machine code cannot be made or run here")
		}
	}()
	config := wazero.NewRuntimeConfigCompiler().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(wire.MaxPages)
	w = &wazeroRunner{runtime: func() wazero.Runtime {
		newRuntime.Lock()
		defer newRuntime.Unlock()
		return wazero.NewRuntimeWithConfig(ctx, config)
	}()}
	_, err = w.runtime.NewHostModuleBuilder("mediabox").
		NewFunctionBuilder().WithFunc(guestRead).Export("read").
		NewFunctionBuilder().WithFunc(guestRecord).Export("record").
		NewFunctionBuilder().WithFunc(guestWarn).Export("warn").
		Instantiate(ctx)
	if err == nil {
		w.module, err = w.runtime.CompileModule(ctx, binary)
	}
	if err != nil {
		return nil, errors.Join(err, w.close())
	}
	return w, nil
}

// check makes an instance, which fails if the module wants more than the three
// functions above. It returns the memory that it starts with.
func (w *wazeroRunner) check(ctx context.Context) (uint32, error) {
	memory, ok := w.module.ExportedMemories()["memory"]
	if !ok {
		return 0, errors.New("the module has no memory")
	}
	instance, err := w.instantiate(ctx)
	if err != nil {
		return 0, err
	}
	for _, name := range []string{"_initialize", "parameters", "run"} {
		if instance.ExportedFunction(name) == nil {
			err = errors.New("the module lacks a function")
		}
	}
	return memory.Min(), errors.Join(err, instance.Close(ctx))
}

func (w *wazeroRunner) instantiate(ctx context.Context) (api.Module, error) {
	// Without a name, there can be many at the same time.
	return w.runtime.InstantiateModule(ctx, w.module, wazero.NewModuleConfig().WithName("").WithStartFunctions())
}

func (w *wazeroRunner) do(r *run, start wire.Start) {
	memory := &guestMemory{limit: uint64(start.MaxPages) * wire.PageSize}
	ctx := context.WithValue(r.ctx, runKey{}, r)
	ctx = experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(
		func(uint64, uint64) experimental.LinearMemory { return memory }))
	instance, err := w.instantiate(ctx)
	if err != nil {
		r.end(ReasonStart, "wazero cannot start the module", err)
		return
	}
	// It has no error, because no file or connection is open.
	defer func() { _ = instance.Close(context.WithoutCancel(ctx)) }()

	_, err = instance.ExportedFunction("_initialize").Call(ctx)
	if err == nil && len(start.Parameters) > 0 {
		err = setParameters(ctx, instance, start.Parameters)
	}
	var results []uint64
	if err == nil {
		results, err = instance.ExportedFunction("run").Call(ctx,
			uint64(start.Job), uint64(start.Flags), uint64(start.Size), start.Extension,
			uint64(start.ReadBytes), uint64(start.Requests))
	}
	r.peak = int64(len(memory.bytes))
	// An error is a trap, or the end of the run that finish knows about.
	o := outcome{trapped: err != nil, refused: memory.refused}
	if err == nil {
		o.code = api.DecodeI32(results[0])
	}
	r.finish(o)
}

// setParameters copies the parameters of the job to where the module wants them.
func setParameters(ctx context.Context, instance api.Module, parameters []int64) error {
	results, err := instance.ExportedFunction("parameters").Call(ctx)
	if err != nil {
		return err
	}
	b := make([]byte, 0, 8*len(parameters))
	for _, p := range parameters {
		b = binary.LittleEndian.AppendUint64(b, uint64(p))
	}
	if !instance.Memory().Write(api.DecodeU32(results[0]), b) {
		return errOutside
	}
	return nil
}

// guestMemory is the memory of one instance. Only the goroutine of the run uses
// it.
type guestMemory struct {
	limit   uint64
	bytes   []byte
	refused bool
}

// Reallocate makes the memory larger, or returns nil to refuse that.
func (m *guestMemory) Reallocate(size uint64) []byte {
	if size > m.limit {
		m.refused = true
		return nil
	}
	if size > uint64(cap(m.bytes)) {
		// With some room, so that growing in small steps does not copy each time.
		larger := make([]byte, size, min(max(size, uint64(cap(m.bytes))*3/2), m.limit))
		copy(larger, m.bytes)
		m.bytes = larger
	}
	m.bytes = m.bytes[:size]
	return m.bytes
}

// Free does nothing. The garbage collector takes the memory when neither wazero
// nor the run uses it.
func (m *guestMemory) Free() {}

// A function below stops the module with a panic, such as when the run has ended.
// wazero turns that into the error of the call.

func runOf(ctx context.Context) *run {
	r, ok := ctx.Value(runKey{}).(*run)
	if !ok {
		panic("mediabox: the module called without a run")
	}
	return r
}

// errOutside stops the module like an access outside of its memory. It does not
// end the run, because finish knows the reason.
var errOutside = errors.New("a pointer outside of the memory")

// guestBytes returns a part of the module's memory.
func guestBytes(module api.Module, pointer, length uint32) []byte {
	b, ok := module.Memory().Read(pointer, length)
	if !ok {
		panic(errOutside)
	}
	return b
}

func guestRead(ctx context.Context, module api.Module, offset int64, pointer, length uint32) int32 {
	r := runOf(ctx)
	to := guestBytes(module, pointer, length)
	data, err := r.read(offset, length)
	if err != nil {
		panic(err)
	}
	return int32(copy(to, data))
}

func guestRecord(ctx context.Context, module api.Module, kind, pointer, length uint32) int32 {
	r := runOf(ctx)
	data := guestOutput(r, module, pointer, length)
	if kind > 0xff {
		kind = 0 // which is no kind
	}
	if err := r.record(wire.RecordKind(kind), data); err != nil {
		panic(err)
	}
	return 0
}

func guestWarn(ctx context.Context, module api.Module, level, pointer, length uint32) {
	r := runOf(ctx)
	r.warnings.add(level, guestOutput(r, module, pointer, length))
}

// guestOutput returns a record or a warning that may be used.
func guestOutput(r *run, module api.Module, pointer, length uint32) []byte {
	data := guestBytes(module, pointer, length)
	if length > wire.MaxRecord {
		r.end(ReasonProtocol, "a record that is too large", nil)
	}
	// The native program puts one byte in front of it.
	if err := r.spend(1 + len(data)); err != nil {
		panic(err)
	}
	return data
}
