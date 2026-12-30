# Design

## What is trusted

| Trusted | Not trusted |
| --- | --- |
| The caller, this package, the Go runtime, wazero, `wasm2c`, the native wrapper in `host/` | The media file, everything in the module, and all output of the native program |

FFmpeg may be taken over by a file. The design only has to hold then: such a
module gets no more than the bytes of the file that it was given, and can return
no more than wrong facts within the limits.

## The boundary

The module has three imports and no others. The build fails if that changes.

| Import | What it does |
| --- | --- |
| `mediabox.read` | Asks for up to 256 KiB of the file |
| `mediabox.record` | Returns a record: facts, tags or packets |
| `mediabox.warn` | Returns the constant text of a warning, without the values in it |

There is no WASI, so there is no function for files, sockets, clocks or random
numbers. FFmpeg's own way to open other files, which some containers use, is
refused in the module too.

A record is a JSON object of at most 64 KiB, or a list of packets in binary form.
The package checks the order, the number and every value: unknown names,
impossible numbers and characters that no technical name has end the run. A
taken-over module can still return wrong facts that look right.

The text of a warning has to be a constant in the data of the module, up to its
end. Its start is not compared, because the linker joins texts that end in the
same way. So a taken-over module can choose among the texts of FFmpeg and their
ends, of which some are only a few characters long, and how often each comes. It
can give away a little of the file like that, or with facts that look right.

## The built files

The caller passes the module and the native program in `Config.Files`, because they
are not part of this package. The package has their checksums and refuses all other
files, so a file that was changed or is of another version never runs. The command
`cmd/fetch`, which downloads them, compares the same checksums before it writes
anything. It sends a token only to the API of GitHub, and not to where that
redirects. `Config.Program` is the one way to run something else, and is trusted.

## One run

Both runners send every request through the same Go code, so limits and results
are the same.

- **Reading.** A range that is not in the file ends the run. The limits for bytes
  and requests are checked before the caller's function is called.
- **A slow or hanging storage.** `Source.ReadAt` runs on a goroutine of its own
  with a buffer of its own. A run never waits for it longer than its limits
  allow. A result that comes later is dropped. A panic in it ends the caller's
  program.
- **Time.** `Work` is the time without waiting for the storage. `Total` is all of
  it.
- **Memory.** The module's memory cannot grow above the limit. The runner itself
  needs some more, and [wazero](#wazero) can need much more.
- **The end.** The first reason counts. It is one of a fixed list, see `Reason`.
  The caller's context and both times are also checked after every read and before
  a good end, because a timer can be late.

The module stops extra lookups by itself before a limit would end the run. The
fact that it looked for is unknown then.

## The native program

`wasm2c` translates the module to C, and `host/main.c` connects it with standard
input and output. [internal/wire](../internal/wire/wire.go) describes the frames
that go over them.

- Accesses outside of the module's memory hit guard pages, which end the run.
  That needs 8 GiB of address space, but no memory. Where the system refuses it,
  such as under `ulimit -v`, `Auto` uses wazero.
- One thread always reads the input. When the caller's process ends for any
  reason, the pipe closes and the program ends, also while it computes.
- It starts with an empty environment, no arguments and no open files but its
  pipes. On Linux and macOS it then gives up the right to open files.
- On Linux it runs from memory that nobody can change. Elsewhere, and where that
  is not allowed, it is unpacked into `Config.ProgramDir` or a private temporary
  folder, and its checksum is compared when an engine starts. Somebody who can
  write there can replace it, so protect the folder.
- An unpacked program that is gone is written again when the next run starts, also
  if its folder is gone. In place of a temporary folder there is a new one, because
  somebody else could have taken the name of the old one.
- The checksum of the module is compared too when an engine starts, because
  warnings are compared with its texts later.

`Auto` falls back to wazero if the program cannot be unpacked or started, and
`Engine.FallbackReason` says why. A run that fails is never repeated in wazero.

## wazero

The module is compiled to machine code when an engine starts, which takes
seconds. Each run gets an instance and a memory of its own. If the system does
not allow machine code to be made, `New` fails.

All memory of a run belongs to the caller's process, and that can be more than
`Limits.Memory`:

- When the module's memory grows, it is copied to a larger one. For a moment there
  are both, together up to twice the limit.
- When the module calls itself for ever, wazero doubles its stack up to a fixed
  size, which takes about 160 MiB in all. It has no option for that.

So one run with the default limits can need about 670 MiB until the garbage
collector has run, and the caller has to plan for that when it starts several at
once. The native program needs its memory in a process of its own, and nothing of
it in the caller's.

## What it does not protect against

- **Faults in wazero, `wasm2c`, a compiler or the processor.** The native program
  is not in a sandbox of the operating system. A fault in `wasm2c` that a file
  can use gives the rights of the caller's user, in another process. With wazero
  it is the caller's own process.
- **Many runs at once.** The caller limits how many there are.
- **Wrong facts.** They are checked for their form, not for being true.
- **The caller's own storage function.** One that never returns keeps its
  goroutine and up to 256 KiB.

## What can come later

Another job, such as writing a part of a file to another container, needs a job
number, a kind of record for its bytes and a writer in its Go options. The
boundary, the limits and the frames stay as they are.
