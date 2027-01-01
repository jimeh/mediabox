# Build and delivery

mediabox needs built files: a WebAssembly module, and a native program for each
platform. They are not in Git and not part of the Go package. This page describes
how a project gets them, how to build them yourself, how they and the command line
program `mediabox` are released, and what the licenses ask for.

## Use mediabox in another project

Create a package in your project that only holds the built files, for example:

```go
// Package media has the built files of mediabox.
package media

//go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64
```

`go generate ./...` downloads the module and the native programs for the platforms
that you list, checks them, and writes them into the folder of that package. It
also writes Go files that embed them:

| File | Content |
| --- | --- |
| `module/mediabox.wasm.gz` | The module |
| `linux_amd64/mediabox.gz` and others | The native programs |
| `files_linux_amd64.go` and others | `Files` with the module and one program |
| `files_other.go` | `Files` with only the module, for every other platform |

Your program only embeds the files for its own platform, which make it about 6 MB
larger. Pass them to mediabox:

```go
engine, err := mediabox.New(ctx, mediabox.Config{Files: media.Files})
```

Without `-platforms`, you get all six. On a platform that is not in your list,
mediabox uses wazero.

Do not set `GOOS` or `GOARCH` when you run `go generate`. Go would build the
command for that system, and could not run it. `-platforms` selects the systems
instead.

### Commit the files or generate them

You can commit the files, or generate them in each fresh checkout and in CI before
you build. Files that are already right are not downloaded again. If you do not
commit them, add them to `.gitignore`:

```gitignore
/internal/media/*/
/internal/media/files_*.go
```

Some projects need more:

- **Programs for `go install`** have to commit the files, because `go install` does
  not run `go generate`.
- **Libraries** should let their caller pass the files. A library cannot run
  `go generate` for the projects that import it.
- **Projects with a `vendor` folder** need
  `go get -tool github.com/jimeh/mediabox/cmd/fetch` before `go mod vendor`.
  Otherwise the command is not in that folder, and `go generate` cannot run it.

### Pin and update the version

The version of mediabox in `go.mod` also pins the built files. mediabox contains
their checksums, and finds the release from them. `go.sum` covers mediabox itself.
So the same `go.mod` and `go.sum` always give the same files or an error, and
nothing ever looks for the latest release.

To change the version, update mediabox and generate the files again:

```sh
go get github.com/jimeh/mediabox@<version>
go generate ./...
```

Also run the second command after a tool such as Dependabot or Renovate has
changed `go.mod`, because `New` only accepts the files of its own version.

Do not add a version to the `go:generate` line. The command of another version
could write files that `New` refuses.

Use a version, and not a commit of `main`. The built files are only released with a
version, so for a commit after it, `go generate` can fail with "there is no such release
or file". If you need such a commit, [build the files yourself](#build-the-files-yourself).

## Build the files yourself

You can build the files instead of downloading them. You need Docker on an amd64
Linux machine, which builds the files for all six platforms. The first build
downloads the compilers and the sources, and compares them with pinned checksums.
Everything is then compiled without a network.

1. Check out the version of mediabox that your project uses, and build the
   platforms that you need:

   ```sh
   git clone https://github.com/jimeh/mediabox
   cd mediabox
   git checkout <version>
   build/build.sh linux_amd64 darwin_arm64
   ```

   Without arguments, `build/build.sh` builds all six. It uses up to 3 processor
   cores, or as many as you set in `JOBS`. It keeps its objects in `.build/`, so
   later builds only do what changed.

2. In your project, use `-from` with the folder of the built files. List only
   platforms that you built:

   ```go
   //go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms linux/amd64,darwin/arm64 -from /path/to/mediabox/internal/embedded/files
   ```

3. Run `go generate ./...`, which now needs no download of the built files.

The build is reproducible: the same version gives the same files, byte for byte, in
every folder and on every computer. `fetch` and `New` check your files against the
same checksums as the released ones, and refuse any others. To use a changed
FFmpeg, see [Use a changed FFmpeg](#use-a-changed-ffmpeg).

## Build the command line program

The releases of the versions have the program `mediabox` for all six platforms.
`go install` cannot build it, because the built files are not in Git. To build it from
a checkout, you need Go but not Docker:

```sh
mise run build:program                # for this system
mise run build:program linux_arm64    # for others, or "all"
```

The result is in `.build/program/<platform>`. This downloads the built files from their
release and checks them. That fails for a commit of `main` whose built files are not
released yet. To use those that you built, set `BUILT_FILES=internal/embedded/files`.

`scripts/build-program.sh` does the work. It gives the built files to Go with
`go build -overlay`, so none of them is ever written into `cmd/mediabox`. The same
commit, version and Go give the same program, byte for byte.

## How the build works

1. `build/toolchain.Dockerfile` makes an image with the compilers and the sources
   of FFmpeg and zlib. `build/sources.txt` pins them by their SHA-256.
2. FFmpeg and zlib are compiled to WebAssembly, with only the parts that reading
   needs. The build fails if the license of FFmpeg would be anything other than the
   LGPL 2.1 or later.
3. They are linked with `module/` to `mediabox.wasm`. The build fails if the module
   has other imports or exports than agreed, which `build/check-module.sh` lists. Each
   build also makes a small module that asks for more, to test this check.
4. `wasm2c` translates the module to C. Zig's compiler builds that together with
   `host/` for each platform.

The files are written to `internal/embedded/files`, which Git ignores. The tests
use them from there.

After a change to the module, the native program or the build, run `mise run build`
and commit `internal/embedded/SHA256SUMS`. CI builds the files again whenever
something that is in them has changed, and compares them with the committed
checksums. You can do the same yourself:

```sh
build/sums.sh --check          # compares the built files with SHA256SUMS
build/build.sh --clean-check   # builds a second time from nothing, and compares
```

## Releases of the built files

All built files together are about 25 MB. In Git, each change would make every
clone larger for good, and nobody can review binary files. Git LFS does not work
with Go modules. So the files are the assets of a GitHub release, and mediabox
only contains their checksums.

The tag of a release is `built-` and the start of the checksum of
`internal/embedded/SHA256SUMS`, so each version of mediabox can find its files.
Versions with the same checksums use the same release, and a change of only Go
code needs no new one. A release is never changed or deleted, because older
versions still need it.

These releases are marked as prereleases. Tools such as mise otherwise list them as
versions of the program, and could install a file of theirs instead of the newest
version.

### Verify a release

A release has attestations, which show that this repository built its files. To check a
file that you downloaded:

```sh
gh attestation verify mediabox_linux_amd64.gz --repo jimeh/mediabox
```

The commit in an attestation is that of the workflow. It can be newer than the commit that
the files were built from, which is the one of the tag.

`fetch` does not need them, because it checks the files against the checksums in
its own version of mediabox.

### When the built files are released

Only mediabox itself needs this. Nobody has to start anything when `SHA256SUMS` has
changed on `main`. The built files are released together with the next
[version](#release-a-version): the workflow "release-please" calls "Release built files"
before it makes the version, unless there is a release with the same checksums already.
Until then, `main` has checksums without a release, which is normal.

"Release built files" builds everything from the commit of the version without a cache,
tests the files on all six platforms, and then makes the tag at this commit and the
release. It stops if the release already exists.

It can also be started by hand, and then takes the newest commit of `main`. That is only
for [repairs](#when-a-release-fails).

To see what would be in a release, `scripts/release-files.sh prepare <folder>` puts
its files into a folder and publishes nothing.

## Update FFmpeg and zlib

Only mediabox itself needs this. The workflow "Update sources" runs every day and opens
one pull request for new versions of FFmpeg and zlib that only fix things. It has the new
versions, the checksums of their archives and the new `SHA256SUMS`. The workflow never
merges and never releases anything.

| | Gets a pull request | Gets an issue |
| --- | --- | --- |
| FFmpeg | A point release of the same branch, such as 9.1.1 after 9.1 | A new branch, such as 9.2 or 10.0 |
| zlib | Any newer version with the same first number, because zlib does not fix older lines. The fixes after 1.3.2 only came in 1.4 | 2.0 |

A release has to be three days old, and its archive must have a valid signature by the
key of its project in `scripts/keys`. Look at the fingerprints and the sources of the keys
in those files. There is one issue for each branch, also after it is closed.

**For an urgent fix**, start the workflow by hand and turn on `now`, which skips the
three days:

```sh
gh workflow run update-sources.yml -f now=true
```

### Review the pull request

Its text says what to check. CI builds everything again and compares the facts of the
test files, but it cannot know whether another file gives other facts now. If so, raise
`factsVersion` in a commit on the branch `update-sources`.

- **The workflow replaces its own commit** when a newer version is ready or `main` has a
  conflict with it, and then also the title and the text. It changes nothing once somebody
  else has a commit on the branch, or has turned on auto-merge. If a newer version is
  ready then, its runs fail until you merge the pull request, or close it and delete the
  branch.
- **Keep the title.** The workflow puts it back, because it goes into the changelog.
- **A pull request that you close** only comes back for other versions, or if you
  start the workflow by hand. To have the files built again too, delete the branch
  first.
- **After the merge**, [release a version](#release-a-version), which also releases the
  built files. The title begins with `fix:`, so the update leads to a new version.

### When a run fails

Nothing is lost, and the next run continues. These failures need a person:

- **A signature is not valid.** Do not use the archive. If the project has a new key,
  compare it with a second source before you put it into `scripts/keys`.
- **The new version does not build**, so the job "build" fails every day. Update
  by hand with `scripts/update-sources.sh pin`.
- **A person changed the branch**, and it does not have the right versions.

GitHub turns off the schedule of a public repository after 60 days without activity, and
sends a mail before. `gh workflow enable update-sources.yml` turns it on again.

The workflow uses the app and the environment of "release-please". Dependabot updates the
Go modules and the GitHub Actions every month.

## Release a version

Only mediabox itself needs this. A version has a tag such as `v1.2.3` and a GitHub
release with the program `mediabox`. [release-please](https://github.com/googleapis/release-please)
makes the tag and a draft of the release. **Merging its pull request is the only step by
hand:**

1. Check that the pull request lists all changes. The workflow "release-please" updates it
   after every push to `main`, also while the built files of `main` are not released.
2. Merge it. It has the next version and its changelog.
3. Wait until the workflow "release-please" is done, which takes about half an hour if
   the built files are new. Until then, do not merge anything that changes
   `.github/workflows`, because GitHub then
   [refuses the tags](#when-github-refuses-a-tag).

After the merge, the workflow does this. If something fails, see
[below](#when-a-release-fails):

1. It [releases the built files](#when-the-built-files-are-released) of the merged commit,
   if they are not released yet.
2. It checks that they are released, and makes the tag and the draft. In the same step, it
   opens the next pull request if there are newer changes.
3. It calls "Release the program". That builds the program from the commit of the tag,
   [signs those for macOS](#sign-the-macos-programs), tests them on all six platforms,
   attests the files, attaches them to the draft, and publishes it. The answer of Apple
   can take some minutes.

**A version is never made without its built files**, because `go generate` in a project
would fail for it, and neither the version nor its tag can be changed later. If they cannot
be built, tested or released, there is no tag and no draft.

**The GitHub release is never published without all of its files.** The tag is there
earlier, and with it the version of the Go package. That does no harm, because the package
does not need the program.

A push to `main` during a release waits for it, and then updates the next pull request.
While a merged pull request has the label `autorelease: pending`, its version is not made
yet, and release-please opens no other one. Every run of the workflow tries to make that
version, from the commit of its merge and not from the newest one.

The version comes from the titles of the commits. Before `v1.0.0`, `fix:`, `perf:` and
`revert:` raise the last number, and `feat:` and breaking changes the one in the middle.
Other types, such as `docs:` or `chore:`, do not lead to a new version.

release-please ignores the releases of the built files, because their tags are not
versions. The highest version that is published is the latest release on GitHub, also if
an older one is published after it.

### What is in a release

| File | Content |
| --- | --- |
| `mediabox_<version>_<os>_<arch>.tar.gz`, or `.zip` for Windows | The program, `LICENSE`, `NOTICE`, the folder `LICENSES`, and `SOURCE.txt`, which says where the source of FFmpeg and zlib is |
| `SHA256SUMS` | The checksums of the archives |

The programs for macOS are signed with a Developer ID, and Apple has notarized them. The
job that signs checks the files of the build against their checksum, and makes a new
`SHA256SUMS`. The tests and the job that publishes check that one, so the bytes that were
tested are those that are published.

The archives have attestations, which show that this repository built them. To check one
that you downloaded:

```sh
gh attestation verify mediabox_<version>_linux_amd64.tar.gz --repo jimeh/mediabox
```

The commit in an attestation is that of the workflow. After a repair, it can be newer than
the commit of the tag, which the program is built from.

To see what would be in a release, commit your changes and run these with the version in
`.github/.release-please-manifest.json`. They publish nothing:

```sh
scripts/release-program.sh prepare v<version> <folder>
scripts/release-program.sh test v<version> <folder>
```

The programs for macOS are not signed then. A [rehearsal](#rehearse-a-release) also signs.

### Sign the macOS programs

macOS refuses to start a program that a browser downloaded, unless it is signed and Apple
has notarized it. The job `sign` of the workflow "Release the program" does both with
`scripts/sign-program.sh`. It runs on macOS, because only the tools of Apple can check the
result. It never runs a program that was built.

- **The hardened runtime** is a condition of Apple. It forbids to run code that a program
  has made itself, which wazero does. `scripts/entitlements.plist` allows that, and
  nothing else.
- **The native program inside of `mediabox`** is not signed with the Developer ID. It is
  packed data until `mediabox` writes it into a temporary folder and starts it.
- **A single program cannot contain the answer of Apple**, so macOS asks Apple for it when
  it starts the program for the first time.

This needs a membership in the Apple Developer Program, and the environment
`macos-signing` in the settings of the repository:

- Limit it to selected branches, and add only the branch `main`.
- Do not add required reviewers or a wait timer, or every release waits for them.

The environment exists. If it is ever deleted, create it again before the next release.
Otherwise GitHub creates it without the limit to `main`, and the release fails, because the
values are empty. It has these values, which must not be set for the whole repository:

| Name | Kind | Value |
| --- | --- | --- |
| `MACOS_CERTIFICATE` | Secret | A certificate of the type Developer ID Application with its key, as a `.p12` file in Base64 |
| `MACOS_CERTIFICATE_PASSWORD` | Secret | The password of the `.p12` file. It cannot be empty |
| `NOTARY_KEY` | Secret | The text of the `.p8` file of a team key for the App Store Connect API, with the role Developer |
| `NOTARY_KEY_ID` | Variable | The ID of this key |
| `NOTARY_ISSUER_ID` | Variable | The issuer ID, which App Store Connect shows above the keys |
| `APPLE_TEAM_ID` | Variable | The ID of the team, ten characters. The certificate must belong to it |

`mise run setup:signing` creates or updates all of this from an item in 1Password. It needs
the [command line program of 1Password](https://developer.1password.com/docs/cli/), and
`gh` with an account that manages the repository. `SIGNING_ITEM` has the names or the IDs
of the vault and the item:

```sh
SIGNING_ITEM="op://<vault>/<item>" mise run setup:signing
```

After that, only `main` may use the environment. Branches that you name after the command
may use it too, until you run it again without them. The item has these fields and files,
in any section:

| Field or file | Value |
| --- | --- |
| `developer-id-application.p12` | `MACOS_CERTIFICATE` |
| `p12-password` | `MACOS_CERTIFICATE_PASSWORD` |
| `notary-key.p8` | `NOTARY_KEY` |
| `notary-key-id` | `NOTARY_KEY_ID` |
| `notary-issuer-id` | `NOTARY_ISSUER_ID` |
| `team-id` | `APPLE_TEAM_ID` |

The workflow "release-please" passes each secret by its name to "Release the program". A new
secret has to be in both workflows, or it is empty.

**The certificate expires.** The programs that are released keep working after that, because
their signatures have a time from Apple. New releases fail until the environment has a new
certificate. Do not revoke the old one, unless somebody else has its key, because macOS
then refuses what it signed.

#### Test without a certificate

`mise run test:signed` packs the program for your Mac, signs it without an identity, and
runs it with both backends. The hardened runtime is the same as in a release. CI does this
on both kinds of Mac.

This only proves that the entitlement is enough on a Mac with System Integrity Protection.
The Macs of GitHub have it turned off, and wazero works there without the entitlement too.
The task prints the state, which `csrutil status` also shows.

#### Rehearse a release

A rehearsal builds, signs and tests a version as a release does, with the real certificate,
but publishes nothing. It takes the tag of any version from `v0.3.0` on, which is the first
with the program, also if that is published:

```sh
gh workflow run release-program.yml -f tag=v<version> -f rehearsal=true
```

To try a change of the signing before it is merged, allow its branch to use the
environment, and take that away afterwards:

```sh
SIGNING_ITEM="op://<vault>/<item>" mise run setup:signing <branch>
gh workflow run release-program.yml --ref <branch> -f tag=v<version> -f rehearsal=true
# When the run is done:
SIGNING_ITEM="op://<vault>/<item>" mise run setup:signing
```

Everybody who can push to an allowed branch can read the secrets, so look at what is on it
before.

The tests of the run do not show what a normal Mac says to a download. To see that, use a
Mac on which `csrutil status` says "enabled":

1. Open the page of the run in a browser, and download the artifact `signed` there. Files
   from `gh run download` do not have the attribute `com.apple.quarantine`, for which macOS
   checks a program.
2. Unpack it, and then the archive for this Mac, in the Finder or with the `tar` of macOS.
   Both pass the attribute on. `xattr mediabox` has to show it.
3. Run the program with both backends:

   ```sh
   ./mediabox probe --json --backend native FILE
   ./mediabox probe --json --backend wazero FILE
   ```

   The first one shows that macOS also starts the native program inside. The second one
   shows that the entitlement is enough.

### When a release fails

Look at which job failed, and at the releases on GitHub, where you can see drafts. Two
commands repair most failures, and both are safe to repeat where the table names them. To
"run release-please" means the first one, and to "run the workflow with the tag" the
second one:

```sh
gh workflow run release-please.yml
gh workflow run release-program.yml -f tag=v<version>
```

| What failed | What is there | What to do |
| --- | --- | --- |
| The build of the built files, or a test of them | Nothing | Run release-please, which builds them again. The next push to `main` does that too |
| The job that publishes the built files | Perhaps the tag `built-…`, a draft or the whole release of them, but no version | Delete the draft if there is one, but never a release that is published. Then run release-please, which uses the tag or the release. If GitHub refused the tag, see [below](#when-github-refuses-a-tag) |
| "Release built files" says that the tag exists at another commit | A tag that another run left, without a release | Delete the tag, then run release-please |
| "Release built files" has a mistake in a script, which is that of the commit of the version | Nothing | Repair it on `main`. If `SHA256SUMS` is still the same there, start "Release built files" by hand, and then run release-please, which uses that release. Otherwise [skip the version](#skip-a-version) |
| "Release built files" says that the release exists already | The release of the built files, which another run made, or which could not be downloaded for a moment | Run release-please. To run the failed jobs again does not help, because they do not look for the release again |
| "release-please" says that the built files are not released, although it did not try to release them | Nothing. The pull request was merged while the run for an earlier push was busy | Nothing. The run for the merge waits behind it and makes the version |
| The commit of the version cannot be built, or its tests fail each time | Nothing | [Skip the version](#skip-a-version) |
| "More than one merged pull request has the label" | The label `autorelease: pending` on several of them | Remove it from those whose version is made or is not wanted |
| "release-please", before it made the draft | Perhaps the tag, but no release | Run release-please |
| "release-please", after it made the draft | A draft, and the merged pull request does not have the label `autorelease: tagged` | Give it that label by hand, and remove `autorelease: pending` if it is there, before "release-please" runs again and makes a second draft, which every push to `main` can cause. Then run the workflow with the tag |
| "release-please", after it changed the labels | A draft, and the label `autorelease: tagged` | Nothing if "Release the program" ran after it. If that was skipped, run the workflow with the tag |
| "Release the program" finds no tag | Perhaps a draft without a tag, because GitHub refused the tag, for example by a rule | Repair that. Delete the draft, change the label back to `autorelease: pending`, and run release-please |
| "Release the program" finds two drafts | Two drafts of the same tag | Check that the label is `autorelease: tagged`. Delete one of the drafts, then run the workflow with the tag |
| "Release the program" finds no draft | Only the tag | Run release-please if the label is still `autorelease: pending`. Otherwise the draft was deleted, and the next version replaces this one |
| The build | The tag and a draft | Run the failed jobs again, or run the workflow with the tag |
| A test or the upload | The tag and a draft, perhaps with some of the files | Run the failed jobs again within seven days, which uses the same signed files. Or run the workflow with the tag, which signs again and replaces the files in the draft |
| The job `sign` | The tag and a draft | See [the messages of the job](#when-the-job-sign-fails) |
| GitHub refuses to publish the draft, after all files were attached | A draft with all files, which were compared a moment before | Run the failed job again. If GitHub still refuses, publish the draft by hand, but only if no other run for the tag has started since the files were compared |
| The script or the workflow has a mistake | The same | Repair it on `main`, then run the workflow with the tag. Only the build uses the scripts of the tag |
| The commit of the tag cannot be built | The same | Delete the draft, but not the tag. The next version replaces it |
| The draft has files that do not belong to it | The same, and the files that the message names | Find out where they came from. Delete them, then run the workflow with the tag |
| The tag is not at the commit that made the version | A tag that release-please did not make, or that somebody moved | Find out who did it. Nothing is built or published from it |
| Something after the release was published | The complete release | Nothing. The failed job says that it is published already if you run it again |

Do not change a draft by hand while "Release the program" runs.

A release that is published is never changed. If its files are wrong, make a new version.
A new run for it fails, because it signs the programs for macOS again, and a signature has
its time. That changes none of the files. It only leaves attestations for files that nobody
gets.

#### When GitHub refuses a tag

GitHub answers "Resource not accessible by integration" or "Not Found" if the files in
`.github/workflows` are not the same in the commit of the version and on `main`. Neither
the token of a workflow nor the app of release-please may make a tag or a draft of such a
commit. This happens if a workflow was changed after the pull request of release-please was
merged, also to repair one. The simplest way is to revert that change on `main`, run
release-please, and make the change again after the release.

If that is not possible, because it was a repair, a person can make what was refused. The
commit is that of the merged pull request. `gh` needs the scope `workflow` for this, which
`gh auth refresh -s workflow` adds:

1. If the tag of the built files was refused, make it, and run release-please:

   ```sh
   gh api repos/jimeh/mediabox/git/refs -f ref=refs/tags/built-<checksum> -f sha=<commit>
   ```

2. If the version was refused, first check that its built files are released. Make the tag
   and the draft, with the text of the changelog. Leave out the first command if the tag is
   at this commit already:

   ```sh
   gh api repos/jimeh/mediabox/git/refs -f ref=refs/tags/v<version> -f sha=<commit>
   gh release create v<version> --draft --verify-tag --title v<version> --notes-file <file>
   ```

   Replace the label `autorelease: pending` of the pull request with `autorelease: tagged`,
   and run the workflow with the tag.

#### Skip a version

This is only possible while the version has no tag:

1. Set `bootstrap-sha` in `.github/release-please-config.json` to the commit of the last
   version that has a tag. Otherwise the next changelog has every change since the first
   version. release-please ignores it once a newer version is made.
2. Remove the label `autorelease: pending` from the merged pull request. The next version
   then has a higher number, and the changes of both.
3. Run release-please, which opens the pull request for it.

#### When the job `sign` fails

Nothing was attached or published. The log of the job has one of these messages:

| Message | What to do |
| --- | --- |
| None, because GitHub did not start the job | The environment `macos-signing` does not allow the branch. [Allow it](#rehearse-a-release) for a rehearsal |
| `These values are empty` | Set them in the environment `macos-signing`. If they are there, check that both workflows pass each secret by its name |
| `MACOS_CERTIFICATE is not valid Base64` or `cannot be opened` | Set the certificate and its password again, for example with `mise run setup:signing` |
| `MACOS_CERTIFICATE does not have exactly one valid certificate` | It has expired, or has another type or team. [Replace it](#sign-the-macos-programs) |
| `codesign did not sign the program` | The text above it has the reason. If it is about a timestamp, the service of Apple did not answer. Run the failed jobs again |
| `Apple did not notarize the programs. The status is "Invalid"` | The log of Apple is above it, and names each problem. Repair that |
| The same with another status | `In Progress` means that 45 minutes were not enough. The first programs of a team can take longer. Another run sends new files and waits from the start, so look at [the status of Apple](https://developer.apple.com/system-status/) before. For `unknown`, the output of `notarytool` is above it. Run the failed jobs again, or check the key and its two IDs. A new agreement that Apple wants somebody to accept can also be the reason |
| `macOS does not find the notarization of the program` | Apple accepted it a moment before. Run the failed jobs again |
| Another one about the program or its signature | The script has a mistake, or a tool of Apple has changed. Repair the script |

## Licenses

The code of mediabox is under the [MIT license](../LICENSE). [NOTICE](../NOTICE)
lists what the built files and the command line program contain, and
[LICENSES](../LICENSES) has the texts of those licenses.

FFmpeg is used under the LGPL 2.1 or later, and its source is not changed. If you
distribute a program that contains the built files, the LGPL asks you to:

- **Say that FFmpeg is in it**, and pass on the license.
- **Offer the source.** Each release has the source archives of FFmpeg and zlib
  that its files were built from. The source archive of its tag has all build
  scripts.
- **Let others use a changed FFmpeg.** mediabox can run another native program from
  a path, so give your users a way to set `Config.Program`.

The command line program `mediabox` does the same. Its archives have the texts of all
licenses, `SOURCE.txt` names the release with the source, and `--program` runs another
native program. It also contains the standard library of Go, `golang.org/x/sys` and
wazero, whose licenses ask to pass on their texts and the notice of wazero. If you
distribute the program, keep the files of its archive together.

The programs that make the test files have GPL parts. They only run in a
container, and nothing of them gets into the built files.

### Use a changed FFmpeg

`Config.Files` only accepts files with the checksums in mediabox. There are two ways
to use others:

| | `Config.Program` | A fork of mediabox |
| --- | --- | --- |
| Who it is for | Users of a finished program that lets them set the path | Projects that build their own program |
| What you change | The path of one native program | `go.mod`, and you build your program again |
| Is it checked? | No, mediabox trusts the program | Yes, against the checksums in the fork |
| Backends | Only the native program | The native program and wazero |

For both, first change the build in a checkout of mediabox:

- `build/sources.txt` has the address and the checksum of the FFmpeg source. Put those
  of your own archive there.
- `build/configure-ffmpeg.sh` has the parts of FFmpeg that are built, such as the
  formats and codecs.

If you distribute the result, offer the source of your FFmpeg and your changes to the
build. The release of mediabox only has the original ones.

#### With `Config.Program`

[Build the program](#build-the-files-yourself) for your platform, and unpack it:

```sh
gzip -d <internal/embedded/files/linux_amd64/mediabox.gz >mediabox
chmod +x mediabox
```

Then give its path in `Config.Program`. mediabox does not fall back to wazero if it
cannot be started.

#### With a fork

1. In the fork, build the files for all six platforms, and commit your changes
   together with the new checksums:

   ```sh
   build/build.sh
   build/sums.sh
   git commit --all
   ```

   Keep the module path `github.com/jimeh/mediabox` in the `go.mod` of the fork. If you
   use another version of FFmpeg, also change `ffmpeg` in `mediabox.go`, which is the
   version that wazero reports.

2. In your project, replace mediabox with the fork, either with a folder or with a
   commit that you pushed:

   ```sh
   # One of these two:
   go mod edit -replace github.com/jimeh/mediabox=/path/to/fork
   go mod edit -replace github.com/jimeh/mediabox=github.com/<you>/mediabox@<commit>

   go mod tidy
   ```

3. Add `-from` with the folder of the built files to the `go:generate` line, as
   [described above](#build-the-files-yourself), and run `go generate ./...`. Without
   `-from`, the command looks for a release that does not exist.

Each computer that runs `go generate` needs the built files, so either commit what it
writes, or build the fork there too.

A `replace` only counts in the `go.mod` of the program that is built. If a library
uses mediabox, the programs that use the library need the `replace` too.
