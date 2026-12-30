# Build and delivery

## Build

```sh
build/build.sh                 # the module and all six programs
build/build.sh linux_amd64     # the module and one of them
build/sums.sh --check          # compares them with internal/embedded/SHA256SUMS
```

It needs Docker on Linux and nothing else. `mise run build` also writes the
checksums. `JOBS` is the number of processor cores that it uses, at most 3 by
default. Objects stay in `.build/`, so later builds only do what changed.

1. `build/toolchain.Dockerfile` makes an image with the compilers and the source
   of FFmpeg and zlib. `build/sources.txt` pins them by their SHA-256.
2. FFmpeg and zlib are compiled for WebAssembly without a network, with only the
   parts that reading needs. The build fails if FFmpeg's license would be another
   one than the LGPL 2.1 or later.
3. They are linked with `module/` to `mediabox.wasm`. The build fails if the
   module has other imports or exports than agreed. A small module that asks for
   more is made each time, to see that this check works.
4. `wasm2c` translates the module to C, and Zig's compiler builds that together
   with `host/` for each platform.

The result is the same byte for byte in every folder and on every computer.
`build/build.sh --clean-check` builds a second time from nothing and compares.
CI builds the files again whenever something changed that is in them, and
compares them with the checksums in the repository. After a change, run
`mise run build` and commit `internal/embedded/SHA256SUMS`.

The files are in `internal/embedded/files`, which Git ignores. The tests use them
from there, and so can another project, with `-from` as described below.

## Why the built files are not in Git

All of them together are about 25 MB. In Git, every change would make each clone
larger for ever, and nobody can review them. Git LFS does not work with Go
modules.

Instead, they are the assets of a GitHub release, and mediabox only contains their
checksums. The tag of the release is `built-` and the start of the checksum of
`internal/embedded/SHA256SUMS`, so each version of mediabox finds its files by
itself. A release is never changed or deleted, because older versions still need
it. Commits that only change Go code have the same checksums, and need no new
release.

After `SHA256SUMS` has changed on `main`, start the workflow "Release built files"
by hand. It builds everything from the source without a cache, tests the files on
all six platforms, and makes the tag and the release. It stops if there is a
release already. If a run was interrupted while it made the release, delete the
draft that it left by hand, and run the failed job again.
`scripts/release-files.sh --dry-run` shows what would be in it.

**There is no release yet.** Until there is one, build the files and use `-from`.

## Use it in another project

A project has a package that only holds the files, for example:

```go
// Package media has the built files of mediabox.
package media

//go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64
```

`go generate ./...` downloads the module and the native program for each of these
platforms, checks them, and writes them into the folder of that package. It also
writes Go files that embed them:

| File | Content |
| --- | --- |
| `module/mediabox.wasm.gz` | The module |
| `linux_amd64/mediabox.gz` and others | The native programs |
| `files_linux_amd64.go` and others | `Files` with the module and one program |
| `files_other.go` | `Files` with only the module, for every other platform |

So a built program only has the files for its own platform, which make it about
6 MB larger. Pass them to mediabox:

```go
engine, err := mediabox.New(ctx, mediabox.Config{Files: media.Files})
```

- Run `go generate` in each fresh checkout and in CI before you build, or commit the
  files. Files that are right already are not downloaded again.
- If you do not commit the files, put them in `.gitignore`:

  ```gitignore
  /internal/media/*/
  /internal/media/files_*.go
  ```

- Do not set `GOOS` or `GOARCH` for `go generate`, because it would build the command
  for that system and could not run it. `-platforms` names the systems.
- Without `-platforms` you get all six. On a system that is not in the list, mediabox
  uses wazero.
- A library that uses mediabox should let its caller pass the files. It cannot run
  `go generate` for those who import it.
- A program that others install with `go install` has to commit the files, because
  that does not run `go generate` either.
- A project with a `vendor` folder needs
  `go get -tool github.com/jimeh/mediabox/cmd/fetch` before `go mod vendor`.
  Otherwise the command is not in that folder, and `go generate` cannot run it.

### Pinning

The version of mediabox in `go.mod` is the pin. It contains the checksums of the
files, and the release follows from them. `go.sum` covers mediabox itself. So the
same `go.mod` and `go.sum` always give the same files or an error, and nothing ever
looks for the latest release.

To change the version, get another one and run `go generate` again, because `New`
only takes the files of its own version:

```sh
go get github.com/jimeh/mediabox@<version>
go generate ./...
```

The second command is also needed after a tool such as Dependabot or Renovate has
changed `go.mod`. Leave out `@<version>` in the directive: the command of another
version could write files that `New` refuses.

### With files that you built

`-from` takes the files from a folder and needs no network. They have to be those of
the same version of mediabox:

```sh
git clone https://github.com/jimeh/mediabox
cd mediabox
git checkout <the version that your project uses>
build/build.sh
```

```go
//go:generate go run github.com/jimeh/mediabox/cmd/fetch -from /path/to/mediabox/internal/embedded/files
```

### While this repository is private

This section goes away if the repository becomes public.

Both `go` and `go generate` have to read the repository. `go` uses Git for that, and
must not ask the public proxy and checksum database:

```sh
go env -w GOPRIVATE=github.com/jimeh/mediabox
```

`go generate` reads the release with the token in `GH_TOKEN`, or else in
`GITHUB_TOKEN`. It only sends it to `api.github.com`. On your own computer, that can
be the token of the GitHub CLI:

```sh
GH_TOKEN=$(gh auth token) go generate ./...
```

The CI of another repository needs a token for both. A deploy key is not enough,
because it cannot read releases.

1. Make a fine-grained personal access token that can only access this repository,
   with only the permission "Contents: read".
2. Add it as a secret of the other repository, such as `MEDIABOX_TOKEN`.
3. In its workflow, before the first other `go` command:

   ```yaml
   - env:
       GH_TOKEN: ${{ secrets.MEDIABOX_TOKEN }}
     run: |
       git config --global url."https://x-access-token:$GH_TOKEN@github.com/jimeh/mediabox".insteadOf https://github.com/jimeh/mediabox
       go env -w GOPRIVATE=github.com/jimeh/mediabox
       go generate ./...
   ```

Git keeps the token in the configuration of that runner, so do this only on one that
is thrown away after the job. GitHub does not give secrets to workflows that start
from a fork. The token has an end date, and removing it ends the access.

## Licenses

The code of mediabox itself is under the [MIT license](../LICENSE).

[NOTICE](../NOTICE) lists what the built files contain, and [LICENSES](../LICENSES)
has the texts. FFmpeg is used under the LGPL 2.1 or later and is not changed.
Whoever passes on a program that contains mediabox has to do what the LGPL asks:

- Say that FFmpeg is in it, and pass on the license.
- Offer the source. Each release has the archives of FFmpeg and zlib next to the
  files that were built from them, and the source archive of its tag has all build
  scripts.
- Let others use a changed FFmpeg. Build one as described above, unpack the program,
  and give its path in `Config.Program`. A program that contains mediabox should let
  its users set that.

  ```sh
  gzip -d <internal/embedded/files/linux_amd64/mediabox.gz >mediabox
  chmod +x mediabox
  ```

The programs that make the test files have GPL parts. They only run in a
container, and nothing of them gets into the built files.
