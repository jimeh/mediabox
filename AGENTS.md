# Agent instructions

mediabox is a Go package that reads the technical facts of media files with
FFmpeg, in isolation. FFmpeg is compiled to WebAssembly. It runs as a native
program that is made from that module, or in wazero.

## What must stay true

- The media file, the module and all output of the native program are untrusted.
  Check every length before you allocate, and every value before you use it.
- The module only has the functions `read`, `record` and `warn` of `mediabox`. It
  gets no file name, network, environment or clock.
- A run always ends within its limits, also if the caller's storage function
  never returns. Its reason is set once, in `run.end`.
- Both runners send every request through `run`. A limit or a check that only one
  of them has is a mistake.
- An error text and a `Report` have nothing from the file, no path and no text of
  the storage or the writer. Titles and tags are only in `Tags`, and the bytes of codec
  headers, which can hold text too, only in `CodecHeaders`. `docs/design.md` has the one
  exception, a module that was taken over.
- Media only goes to the caller's `io.Writer`, and only after `boxes.go` has checked its
  outer boxes. Never say that a result is safe to decode.
- When the same file can give other facts than before, raise `factsVersion`.

## Where things are

| Path                | Content                                                             |
| ------------------- | ------------------------------------------------------------------- |
| `*.go`              | The API, limits, the run that both runners share, checks of records |
| `internal/wire`     | The frames between the package and the native program               |
| `internal/native`   | Unpacks and starts the native program                               |
| `internal/embedded` | The checksums of the built files, which are in its folder `files`   |
| `cmd/fetch`         | Gets the built files from the release, for projects that use them   |
| `cmd/mediabox`      | The command line program, and its JSON. `docs/cli.md` describes it  |
| `internal/testbed`  | Only for tests: small modules, and a native program that is faked   |
| `tools/player`      | Plays files from segments in a browser. Only for tests by hand     |
| `testmedia/`        | Media files, and the tests that read them                           |
| `module/`, `host/`  | The module and the native program in C                              |
| `build/`            | Builds both in a container                                          |
| `fuzz/`             | Tests the C code with sanitizers and fuzzing. `README.md` has more  |

## Commands

[Mise](https://mise.jdx.dev) installs the pinned tools and runs every task. Run
`mise run setup` first, and `mise run verify` before you finish.

| Task             | What it does                                                           |
| ---------------- | ---------------------------------------------------------------------- |
| `setup`          | Installs the pinned tools and the pre-commit hook                      |
| `setup:signing`  | Makes the environment with the certificate for macOS. For a person     |
| `build`          | Builds the module and the programs, and writes their checksums. Docker |
| `build:program`  | Builds the program `mediabox`, with built files that it downloads      |
| `check`          | Runs every check that needs neither Docker nor the built files         |
| `check:sums`     | Checks that the built files have the committed checksums               |
| `test`           | Runs the Go tests, and skips those of files that are not built         |
| `test:built`     | Runs the Go tests, and fails if the built files are missing            |
| `test:consumer`  | Uses the built files from another module, as a project does            |
| `test:program`   | Packs the program as a release does, and runs it. Needs built files    |
| `test:signed`    | Signs the program for this Mac without a certificate, and runs it      |
| `test:scripts`   | Tests the scripts for updates, signing and releases, with fakes. Linux |
| `test:c`         | Tests the C code with sanitizers and fuzzing, for a minute. Docker     |
| `test:media`     | Tests with generated media files, and with changed ones. Docker        |
| `test:public`    | Tests with files that others published. Docker, downloads 45 files     |
| `player`         | Plays files in a browser from segments, to test by hand. Needs built files |
| `fuzz`           | Runs each fuzz test for 30 seconds                                     |
| `lint`           | Runs the linters below                                                 |
| `lint:go`        | Lints the Go code for all six platforms                                |
| `lint:shell`     | Lints the shell scripts                                                |
| `lint:python`    | Lints the Python files                                                 |
| `lint:docker`    | Lints the Dockerfiles. Does not need Docker                            |
| `lint:workflows` | Checks the GitHub Actions workflows                                    |
| `lint:c`         | Lints the C code. Docker                                               |
| `format`         | Formats all Go files, shell scripts and Python files                   |
| `format:check`   | Checks the formatting                                                  |
| `verify`         | Runs everything that CI runs on Linux. Docker                          |

- The pre-commit hook in `lefthook.yml` checks the staged files, and lints Go only
  for your own platform. `check` does the rest.
- CI runs every job for every push to every pull request, whatever changed. Its job
  `required` is the only check that a merge needs, and passes only if all others
  succeeded. A new job that has to pass must be in its `needs`.
- The built files are not in Git, but assets of a release. Tests get them from
  `testbed.BuiltFiles`, and callers of `New` from `cmd/fetch`.
- They are released with the next version, and not when `SHA256SUMS` changes. So it is
  normal that those of `main` are not released. "release-please" calls the workflow
  "Release built files" for that. Never start it by hand unless you were asked to. Never
  run `scripts/release-files.sh publish` yourself, and never change or delete a release.
  `prepare <folder>` of that script is safe.
- release-please makes the versions of the package, from the titles of the commits. Merging
  its pull request releases the built files and the version without another step, so never
  do that yourself. Until that release is done, nothing that changes `.github/workflows` may
  be merged. `docs/build.md` says why.
- It only makes a tag and a draft. The workflow "Release the program" attaches the program
  `mediabox` to the draft and publishes it. Never run `scripts/release-program.sh publish`
  yourself. `commit`, `prepare` and `test` are safe. Its part `test` also runs with the
  Bash 3.2 of macOS, which does not stop after a subshell `( )` that failed, not even
  with `set -e`.
- Its job `sign` is the only one with the certificate of Apple. Nothing that was built may
  run in it, and `scripts/sign-program.sh` has to be valid for Bash 3.2. The jobs after it
  only use the files that it made. Never run `scripts/set-up-signing.sh` yourself, and
  never start a rehearsal unless you were asked to. `docs/build.md` describes both.
- `scripts/entitlements.plist` has the only entitlement. A test on GitHub's Macs cannot
  show that it is needed or enough, because their System Integrity Protection is off.
- The workflow "Update sources" makes pull requests for FFmpeg and zlib with
  `scripts/update-sources.sh`. If a file names one of these versions, that script has to
  change it too. `docs/build.md` has the rules.
- `test` needs a C compiler for the race detector.
- An input that `fuzz` finds is written to `testdata/fuzz`. Commit it with the fix.
- What `test:c` finds can be a fault in released programs. Report it in private, and do not
  put the input or the details into a commit, a pull request or a log of CI. A new file in
  `module/` that reads untrusted bytes needs a fuzzer. `fuzz/README.md` says how.

## Go code

- **Opening files and starting processes** is forbidden in every package without
  an exception, also in tests. Only `internal/native` may, and for tests
  `internal/testbed` and `testmedia`. `cmd/fetch` and `tools/player` may open files, and are the
  only ones that may use the network. In `cmd/mediabox`, only `open.go` and `main_test.go` may
  open files. The exceptions are in `.golangci.yml`. Never
  use a `nolint` comment for it, which `lint:go` rejects. The linter knows these
  functions by name, so add any that are missing.
- **Tests that depend on time** use `testing/synctest`, with a native program that
  runs on a goroutine. Real processes and wazero cannot run inside it.
- **Behaviour of the module** in a test is a `testbed.Script`. The small module
  and the fake native program both understand it. After a change of a `.wat` file,
  run `scripts/wat.sh`, which needs the image of `build/toolchain.sh`.
- **Media files** that others made are only opened in a container without a
  network. `scripts/test-media.sh` does that, and passes flags to the test binary.
  With `-update` it writes the facts to `testmedia/facts`. Check each change by
  hand. What is known to be wrong is in `testmedia/faults.txt`.
- **No Go file** may be in a folder with C files, because Go would compile those.
