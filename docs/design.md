# Design

mediabox runs FFmpeg on files that nobody has checked. This page describes what
keeps such a file from doing harm, and what mediabox
[does not protect against](#what-it-does-not-protect-against).

## What is trusted

| Trusted | Not trusted |
| --- | --- |
| The caller, this package, the Go runtime, wazero, `wasm2c`, the native wrapper in `host/` | The media file, everything in the module, and all output of the native program |

The design assumes that a file can take over FFmpeg. The module then still gets no
more than the bytes of the file that it was given, and can do no more than return
wrong facts, or [other media](#media-in-the-result), within the limits.

## The boundary

The module can only call three functions outside of itself. The build fails if that
changes.

| Import | What it does |
| --- | --- |
| `mediabox.read` | Asks for up to 256 KiB of the file |
| `mediabox.record` | Returns a record: facts, tags, codec headers, packets, key frames or a part of a film |
| `mediabox.warn` | Returns the constant text of a warning, without the values in it |

The module does not get WASI, the usual system interface of WebAssembly, so it has
no function for files, sockets, clocks or random numbers. Some containers can ask
FFmpeg to open other files. The module refuses that too.

A record has at most 64 KiB. It is a JSON object, or has a binary form for packets, for key
frames, for a part of a codec header and for media. The package checks the order and number of the records,
and every value in them.
An unknown name, an impossible number or a character that no technical name has
ends the run. A module that was taken over can still return wrong facts that look
right.

The bytes of a codec header and of media are the only parts of a record that the package does not
look into. Of media it checks [the outer boxes](#media-in-the-result). For a codec header, it checks the size before it takes memory for it, and only returns it
in `Probe.CodecHeaders`, if the caller asked. The limits for each header and for
all together are fixed. The package decides by itself which headers have to be left
out, and refuses a module that decides otherwise.

The text of a warning has to be a constant in the data of the module, or the end
of one. The package cannot ask for the whole constant, because the linker stores a
text that is the end of a longer one only once. So a module that was taken over can
choose among the texts of FFmpeg and their ends, some of which are only a few
characters long, and how often it sends each. In that way, or with facts that look
right, it can give away a little of the file.

## The built files

The caller passes the module and the native program in `Config.Files`, because they
are not part of this package. The package has their checksums and refuses all other
files, so a file that was changed or is of another version never runs. The command
`cmd/fetch`, which downloads them, checks them against the same checksums before it
writes anything. `Config.Program` is the only way to run something else. mediabox
trusts that program.

## One run

A run is one job on one file, such as `Probe`. The native program and wazero send
every request through the same Go code, so limits and results are the same.

- **The job.** The module gets numbers and no text: the job, the size of the file, its
  extension as a number, two limits, and up to 32 parameters, such as the stream whose key
  frames are wanted, or the places from [the list of key frames](#the-list-of-key-frames). The module
  says where in its memory the parameters go. That address
  is not trusted, so one outside of the memory ends the run.
- **Reading.** A range that is not in the file ends the run. The limits for bytes
  and requests are checked before the caller's function is called.
- **Slow or hanging storage.** `Source.ReadAt` runs on its own goroutine, with its
  own buffer. A run never waits for it longer than its limits allow. A result that
  comes later is dropped. A panic in it ends the caller's program.
- **Slow or hanging writers.** The `io.Writer` for a part of a film runs on its own goroutine too,
  with bytes that nobody else uses until it returns. If the run ends before that, they belong to the
  writer from then on. What the writer says is only in the error that an `Error` wraps.
- **Time.** `Work` limits the time without waiting for the storage or the writer. `Total` limits
  the whole time.
- **Memory.** The module's memory cannot grow above the limit. The native program
  needs a little more around it, and [wazero](#wazero) can need much more.
- **The end.** The first reason to end a run is the one that is reported. It is one
  of a fixed list, see `Reason`. The caller's context and both times are also
  checked after every read and before a run succeeds, because a timer can be late.

Some facts need more reading than the rest. The module gives up on those by itself
before they would reach a limit. The run then succeeds, and that fact is unknown.

`Packets` and `KeyFrames` return a part of their list if a limit ends the run. The module
therefore hands over what it has before each request for more of the file.
[Key frames](key-frames.md) describes how much of a file is read for them.

## Media in the result

`WriteHeader` and `WriteSegment` return a part of the film itself. Another program reads that next, so
this is a larger exception than a codec header.

**Copying a film does not make it safe.** A picture that attacks a decoder goes through a healthy module
as it is. And a module that was taken over can return any bytes that pass the check below.

What stays as it was: the module has no name, network, environment or clock, each run has a process or
an instance of its own, and the result counts for `Limits.Output`. So what one file does to the module
cannot reach the result of another one.

The package looks at the outer boxes of the MP4 before the bytes go to the caller's writer:

| Part | What it can have |
| --- | --- |
| Header | One `ftyp` and then one `moov`, whose tracks are exactly those that the module named before. It is only handed over as a whole |
| Segment | Fragments, each with one `moof` and then one `mdat`. Each track is one of those, and has a time that is not before 0. The size of every sample is known, and all runs of samples are inside the `mdat` |

The head of a fragment is checked before its data is handed over. It can have at most 1 MiB, and so can
each of the two boxes of a header. So the result never begins as HTML or a playlist does.

If the caller wants only sound, the module still names the film, because the film says where a segment
begins. It is then none of the tracks that the boxes may have.

The names of the codecs, which the caller puts into a playlist, do not come from the module. The package
makes them from the boxes of the finished header, so they say the same as the header. They only have fixed
letters and numbers, and no text of the file. So a name cannot add a line or an attribute to a playlist. A box
that is missing, too short or odd gives an empty name, and never an error. If the numbers in a damaged header
contradict each other, the name can, too, and a player can refuse it. And a module that was taken over can
write a header that describes something else, and then the names do, too.

The check of the boxes does not prove that:

- the pictures and the sound are valid, or are those of the file,
- the description of a track in the header is right, has nothing hidden in it, and names no other file
  as the place of its samples, or
- a segment is complete. Only the end of the run without an error says that.

For the caller, that means:

- **Browsers.** A browser expects hostile media and has a sandbox for it. But if it took the bytes for
  HTML, they would be a script of your site. Serve them with a fixed type, such as `video/mp4`, and with
  `X-Content-Type-Options: nosniff`.
- **A native FFmpeg** or another player without a sandbox reads the same hostile pictures as if it had the
  file. Give it no network, and no file but this one. FFmpeg does not open a file that a header names,
  unless it is told to with `enable_drefs`.
- **More of the file can leak.** With facts, a module that was taken over can give away a little. With
  media, it can hide as much as `Limits.Output` allows. If a viewer may see the film but not its other
  tracks or its tags, a hostile file could show those. It has nothing of other files that it could show.

### The list of key frames

A segment starts where the list of `KeyFrames` says. The list is output of the module, and the caller
stores it and gives it back. So it is as untrusted as the file. It can belong to another file, or have
been changed. The module compares the time of the key frame that it finds with the list, and ends the run
with `invalid` if that is another one. A wrong list cannot do more than a wrong file: every read still
goes through the limits and has to be inside the file.

A caller who makes a playlist from the list has to expect many entries, and times that make no sense.

## The native program

`wasm2c` translates the module to C, and `host/main.c` connects it with standard
input and output. [internal/wire](../internal/wire/wire.go) describes the frames
that go over them.

- An access outside of the module's memory hits a guard page, which ends the run.
  That takes 8 GiB of address space, but no memory. Where the system refuses it,
  such as under `ulimit -v`, `Auto` uses wazero.
- One thread always reads the input. When the caller's process ends for any
  reason, the pipe closes and the program ends, even in the middle of its work.
- On Linux and macOS it is in a process group of its own. Ctrl-C in a terminal sends a
  signal to the whole group of the caller, so it does not reach the program, and the
  caller decides whether the run ends.
- It starts with an empty environment, no arguments and no open files except its
  pipes. On Linux and macOS it then gives up the ability to open files. On Windows
  it still gets `SYSTEMROOT`, which Go copies from the caller's environment, and on
  arm64 `PROCESSOR_ARCHITECTURE`, which Windows sets.
- On Linux it runs from memory that nobody can change. Elsewhere, and where that
  is not allowed, it is unpacked into `Config.ProgramDir` or a private temporary
  folder, and its checksum is compared when an engine starts. Somebody who can
  write there can replace it, so protect the folder.
- If the unpacked program or its folder is deleted, the program is written again
  when the next run starts. A temporary folder is then replaced by one with a new
  name, because somebody else could have taken the old name.
- The checksum of the module is also compared when an engine starts, because the
  package later compares warnings with the texts in it.

`Auto` falls back to wazero if the program cannot be unpacked or started, and
`Engine.FallbackReason` says why. A run that fails is never repeated in wazero.

## wazero

The module is compiled to machine code when an engine starts, which takes
seconds. Each run gets its own instance and memory. If the system does not allow a
process to make machine code, `New` fails.

All memory of a run belongs to the caller's process, and that can be more than
`Limits.Memory`:

- When the module's memory grows, it is copied to a larger one. For a moment both
  exist, and together take up to twice the limit.
- If the module calls itself without end, wazero doubles its stack up to a fixed
  size, which takes about 160 MiB in all. wazero has no option to change that.

So one run with the default limits can need about 670 MiB until the garbage
collector has run. Plan for that if you start several at once. The memory of the
native program is in its own process, and none of it in the caller's.

## What it does not protect against

- **Faults in wazero, `wasm2c`, a compiler or the processor.** The operating system
  does not put the native program in a sandbox. If a file can exploit a fault in
  `wasm2c`, it gets the rights of the caller's user, in another process. With wazero,
  it gets into the caller's own process.
- **Many runs at once.** The caller has to limit how many there are.
- **Wrong facts.** The package checks the form of facts, not whether they are true.
- **Hostile pictures and sound** in the result, see [above](#media-in-the-result).
- **The caller's own functions.** A storage function or a writer that never returns keeps its
  goroutine, and up to 256 KiB or the bytes that it was given, at most about 2 MiB.

## What can come later

mediabox reads facts, packets and key frames, and copies parts of a film. Another job, such as one that
converts sound, would need a job number, and its parameters and records. The boundary, the limits and the
frames would stay as they are.
