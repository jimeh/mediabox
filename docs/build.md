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

## Why `main` has no built files

All of them together are about 25 MB. In Git, every change would make each clone
larger for ever, and nobody can review them. A program that downloads them would
break a plain `go build`, and Git LFS does not work with Go modules.

Instead, the workflow "Built files", which is only started by hand, adds a branch
`dist/<commit of main>`. It has one commit more, with the built files and the
source of FFmpeg and zlib. A branch is never moved or deleted, because others use
its commit. There is one branch for each build, because Go downloads a single
commit if it is the last one of a branch, and otherwise the whole history.

`scripts/dist.sh` tests the same commit from another module and then makes the
branch locally. It stops if the branch is there already, and pushes nothing.

To clone without these branches:

```sh
git clone --single-branch https://github.com/jimeh/mediabox
```

## Use it in another project

```sh
go get github.com/jimeh/mediabox@<commit of a dist/ branch>
```

The module is a download of about 25 MB with the programs for all platforms. A
built program only has those for its own platform, which makes it about 6 MB
larger, and wazero.

### While this repository is private

`go` has to read it with Git, and must not ask the public proxy and checksum
database:

```sh
go env -w GOPRIVATE=github.com/jimeh/mediabox
```

The CI of another repository needs the right to read this one, and nothing else.
A **read-only deploy key** gives just that:

1. Make a key pair without a password: `ssh-keygen -t ed25519 -f mediabox -N ""`.
2. Add `mediabox.pub` here as a deploy key, without write access.
3. Add the content of `mediabox` as a secret of the other repository, such as
   `MEDIABOX_KEY`.
4. In its workflow, before the first `go` command:

   ```yaml
   - env:
       KEY: ${{ secrets.MEDIABOX_KEY }}
       GH_TOKEN: ${{ github.token }}
     run: |
       install -m 700 -d ~/.ssh
       install -m 600 /dev/null ~/.ssh/mediabox
       printf '%s\n' "$KEY" >~/.ssh/mediabox
       gh api meta --jq '.ssh_keys[] | "github.com " + .' >>~/.ssh/known_hosts
       git config --global core.sshCommand "ssh -i ~/.ssh/mediabox -o IdentitiesOnly=yes"
       git config --global url."git@github.com:jimeh/mediabox".insteadOf https://github.com/jimeh/mediabox
       go env -w GOPRIVATE=github.com/jimeh/mediabox
   ```

GitHub does not give secrets to workflows that start from a fork. A key can only
belong to one repository, and removing it ends the access.

## Licenses

[NOTICE](../NOTICE) lists what the built files contain, and [LICENSES](../LICENSES)
has the texts. FFmpeg is used under the LGPL 2.1 or later and is not changed.
Whoever passes on a program that contains mediabox has to do what the LGPL asks:

- Say that FFmpeg is in it, and pass on the license.
- Offer the source. A `dist/` branch has the archives and all build scripts next
  to the files that were built from them.
- Let others use a changed FFmpeg. Build one as described above, and give the path
  of the program in `Config.Program`. A program that contains mediabox should let
  its users set that.

The programs that make the test files have GPL parts. They only run in a
container, and nothing of them gets into the built files.
