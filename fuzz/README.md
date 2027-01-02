# Tests of the C code

These tests run our own C code natively, with inputs that a fuzzer changes. Sanitizers check
each access to memory, and that numbers do not overflow or lose a part without a cast.
Nothing of the tests gets into the built files.

```sh
mise run test:c                                         # everything, one minute of fuzzing
MEDIABOX_FUZZ_TIME=600 mise run test:c                  # longer
scripts/test-c.sh host -max_total_time=600 seeds/host   # one fuzzer, with flags of libFuzzer
```

| Fuzzer | What it tests | With |
| --- | --- | --- |
| `host` | `host/main.c`, in a process of its own for each input, over real pipes. The module in it is the small one of the Go tests | AddressSanitizer and UndefinedBehaviorSanitizer |
| `host-thread` | The same, for the answers that its two threads share | ThreadSanitizer |
| `fragments` | `module/fragments.c` and `module/io.c`, with a file from memory in place of the host | AddressSanitizer and UndefinedBehaviorSanitizer, as 32-bit code |
| `keys` | `module/keys.c` and `module/film.c`, with a list of packets and an index in place of FFmpeg | The same as `fragments` |
| `segment` | `module/segment.c`, `module/codecs.c`, `module/edits.c`, `module/order.c` and `module/sets.c`, with a list of packets and a stand-in for the muxer | The same as `fragments` |

They run at the same time in the image `mediabox-fuzz`, without a network. `seeds.py` makes
the inputs that they start with. After that, the test runs all inputs in a build that
measures the coverage, prints how many lines ran, and fails if a function of the tested files
never ran.

The harnesses also check what a sanitizer cannot see:

- `host.c` checks that the program refuses each frame that is wrong and no other one, that it
  ends as it should, that its output has the right frames, and that no thread waits for an
  answer that is there.
- `fragments.c` checks each request against the file, the limits and the buffer that it is
  for, and compares what FFmpeg would get with the file. It also jumps to a fragment whose place
  the input has, as a segment does with a list that the caller gives back. Then it reads some
  fragments with up to 10 tracks of any size, a part of each in turn, and no request may start at
  bytes that were read before. At the end, it has to be right about a file that was cut off.
- `keys.c` checks that the list has exactly the key frames of the packets if it does not use the
  index, or if the index is right. The index can stop early, have wrong places and times, or name
  pictures behind the end of the file, and times can go back and repeat. The parser can find other
  key frames than the file marks, a block of Matroska can be marked and have no picture, and the file
  can end inside of a picture. If the module uses an index that is wrong, then nothing that was read
  may contradict it, its places have to grow, and its last entry has to be right. A key frame of
  Matroska can have the place of an earlier block with the same time.
  Of an MP4 file in fragments, the module has to read all heads before it uses the index. That can
  fail, and then it has to go through the packets from the start. A file may only be opened again if
  its index is refused.
  The index moves in the memory with every call, so a pointer that is used too long is a fault.
- `segment.c` makes a film into segments. Together they must have each packet of the file exactly
  once, with the same times as one segment with the whole film, and the times of decoding have to go
  on from one to the next. The lengths of the sound that the file says can be wrong by one unit, and
  then no small gap may be between two packets. The sound can be stored before its picture or behind it, in each track
  by another time of up to 25 seconds, which can change, and with gaps. The module may not read on when it has
  all of it. An edit list
  can hide pictures at the start and at the end. Then each of these has to be in the first or the last
  millisecond, also when it is decoded at the start, and all others have the times of the original. In half of the inputs, the film and the
  numbers of the host can be anything. Then it only checks what goes to the muxer.
  Some inputs make each result a second time without the film. Then the muxer must get the same sound in
  the same fragments, and the module must read the same packets. The header of HEVC can have any bytes,
  and the name of the codec has to say the same numbers.

`fragments`, `keys` and `segment` try thousands of inputs in a second. `host` starts a process for each,
and only tries about 50. In a minute it does little more than the inputs of `seeds.py` and
their closest changes, so run it for longer after a change of `host/main.c`.

The compiler is clang from Debian, because none of the toolchain can do all of this. The
clang of wasi-sdk only makes WebAssembly, Zig has no runtime for AddressSanitizer, and gcc
has no fuzzer. `clang-format` of the same image checks the form of the C files in this folder.

## When a test finds something

The log names the fault, and `.build/fuzz/found` has the input. To repeat it:

```sh
scripts/test-c.sh fragments found/fragments-crash-<checksum>
```

It can be a fault in programs that are in use. **Report it in private first**, and do not
put the input or the details into a commit, an issue or a pull request. For the same reason,
the log of CI only says which fuzzer has found something. Run the test on your own computer
to see what. When the fix is released, add the input to `seeds.py`.

## What it can miss or make up

The module is really compiled to WebAssembly. `fragments`, `keys` and `segment` are built as 32-bit code
for x86, where `long`, `size_t` and pointers have 4 bytes and `int64_t` is aligned to 8, as in
wasm32. So a calculation that overflows only with these sizes does so here too. 64-bit code
would miss it.

These differences remain:

- **It finds more than can happen in the module.** Address 0 can be read there, and a read
  outside of a variable only gets other bytes of the module's own memory. Here, both are
  faults. They are still mistakes, and can lead to wrong facts.
- **It misses faults of the real compiler and libraries.** Those are the clang of wasi-sdk
  with `-O3`, wasm2c, Zig's compiler and wasi-libc. `mise run test:media` tests the real
  files with changed media.
- **The stack and the memory are larger** than the 4 MiB and the limit that the module has.
  So it does not find too deep calls, or what happens when memory runs out.
- **FFmpeg is a stand-in.** For `fragments` it only reads and jumps, and says which streams
  there are. For `keys` it has packets, and an index that it sorts, changes while it reads, and
  follows to wrong places as FFmpeg does for each format. Real FFmpeg could still do some of this
  in another way. `testmedia/keyframes_test.go` compares real files with their packets.
  For `segment`, seeking ends at the right packet or at another one, and the muxer only looks at what
  it gets. `module/seek.c` and `module/output.c` mostly call FFmpeg, so no fuzzer has them.
  `mise run test:media` runs both with changed files.
- **A wrong result of `fragments` is no fault.** A box that is read past its end, but within
  the bytes that were received, is not found. `testmedia/fragments_test.go` checks the results.
- **A cast hides a lost part of a number**, because it says that this is wanted.
- **Variables that were never set** are not found, because that needs MemorySanitizer, which
  has no 32-bit version.

`host` is built for 64-bit Linux with glibc, and not with musl. The code for macOS and
Windows, and for kernels without `close_range`, does not run. The limit for open files is not
set, because a sanitizer could not write its report then. ThreadSanitizer only sees the order
that the threads had in a run, so it can miss a mistake that needs rare timing.

## Add a fuzzer for a file of `module/`

1. Write `fuzz/<name>.c` with `LLVMFuzzerTestOneInput`. `fragments.c` is an example. It
   includes the sources of the module, so that it can clear their variables between inputs.
   What the host did not write into a buffer is poisoned, so a read of it is a fault, and so
   are old bytes behind a new answer.
2. Add the name to `PARTS` in `Makefile` and to `fuzzers` in `run.sh`.
3. Add its inputs to `seeds.py`, one for each kind of file that the code knows. An input
   should be small, because the fuzzer then needs less time for it.
4. If it needs more of FFmpeg, add the files to `FFMPEG_OBJECTS`. Prefer a stand-in where
   the code of FFmpeg is not what you want to test.
5. Put a fault into the new code, and check that the test finds it. Do not commit that.
