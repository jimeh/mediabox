#!/usr/bin/env bash
# Attaches the program mediabox to the GitHub release of a version, and publishes it.
# release-please makes the tag and a draft of the release before.
#
#   scripts/release-program.sh commit <tag>
#       prints the commit to build, and fails unless it is certain
#   scripts/release-program.sh prepare <tag> <folder> [platform...]
#       builds and packs the program into a new or empty folder, for all platforms or only
#       these. Needs no token. BUILT_FILES is as for build-program.sh
#   scripts/release-program.sh test <tag> <folder> [checksum]
#       tries the program for this system that prepare packed. With a checksum, SHA256SUMS
#       has to have that one
#   scripts/release-program.sh publish <tag> <commit> <folder>
#       attaches the files to the draft and publishes it. Can be run again after a failure
#
# Only the workflow "Release the program" publishes. It attests the files before. Only
# publish needs gh, and GH_TOKEN has to be a token that can write. It runs no Go and
# nothing that was built.
#
# "test" also runs on macOS and Windows, so all of this file has to be valid for Bash 3.2.
set -euo pipefail
shopt -s inherit_errexit 2>/dev/null || true # which that version does not have

mode=${1:-}
case $mode:$# in
  commit:2) ;;
  prepare:1 | prepare:2) mode=usage ;;
  prepare:* | test:3) folder=$3 ;;
  test:4) folder=$3 sums=$4 ;;
  publish:4) commit=$3 folder=$4 ;;
  *) mode=usage ;;
esac
if [[ $mode == usage ]]; then
  echo "usage: scripts/release-program.sh commit <tag> | prepare <tag> <folder> [platform...] |" \
    "test <tag> <folder> [checksum] | publish <tag> <commit> <folder>" >&2
  exit 2
fi

say() { echo "$*" >&2; }

fail() {
  say "$@"
  exit 1
}

tag=$2
readonly number='(0|[1-9][0-9]*)'
readonly version_tag="^v$number\.$number\.$number\$"
if [[ ! $tag =~ $version_tag ]]; then
  say "The tag has to be like v1.2.3."
  exit 2
fi
version=${tag#v}
if [[ $mode == prepare ]]; then mkdir -p "$folder"; fi
# Also makes a path of Windows one that Bash knows.
if [[ $mode != commit ]]; then folder=$(cd "$folder" && pwd); fi
if [[ ${BUILT_FILES:-} ]]; then
  BUILT_FILES=$(cd "$BUILT_FILES" && pwd)
  export BUILT_FILES
fi
cd "$(dirname "$0")/.."
source scripts/platforms.sh

export GH_REPO=jimeh/mediabox
export LC_ALL=C # sorts the same everywhere
readonly manifest=.github/.release-please-manifest.json

sum_of() {
  local sum
  # Older versions of macOS only have the second one.
  if command -v sha256sum >/dev/null; then sum=$(sha256sum <"$1"); else sum=$(shasum -a 256 <"$1"); fi
  echo "${sum%% *}"
}

# Prints the name of the archive for a platform such as linux_amd64.
archive_for() {
  if [[ $1 == windows_* ]]; then echo "mediabox_${version}_$1.zip"; else echo "mediabox_${version}_$1.tar.gz"; fi
}

# --- commit ---

# Prints the version in the manifest of a commit.
version_at() { git show "$1:$manifest" | jq --exit-status --raw-output '."."'; }

# release-please does not compare a tag that exists already with its own commit, so the tag
# alone does not prove that somebody reviewed what it points to. Every change of main came
# through a pull request, and only one commit of it made this version.
find_commit() {
  local commit type before after
  git fetch --quiet --no-tags origin "refs/tags/$tag" || fail "The tag $tag cannot be read. If there is none, see \"When a release fails\" in docs/build.md."
  commit=$(git rev-parse FETCH_HEAD)
  type=$(git cat-file -t "$commit")
  if [[ $type != commit ]]; then fail "The tag $tag points to a $type and not to a commit, so release-please did not make it."; fi
  # After the tag, so that a commit that came in between is there.
  git fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main
  if ! git merge-base --is-ancestor "$commit" refs/remotes/origin/main; then
    fail "The tag $tag points to the commit $commit, which is not on main."
  fi
  after=$(version_at "$commit") || fail "The commit $commit has no version in $manifest."
  before=$(version_at "$commit^") || fail "The commit before $commit has no version in $manifest."
  if [[ $after != "$version" || $before == "$version" ]]; then
    fail "The tag $tag points to the commit $commit, which changed the version from $before to $after and not to $version."
  fi
  echo "$commit"
}

# --- prepare ---

# Fails unless the program is made from exactly what is in the commit.
check_tree() {
  local found changes
  found=$(version_at HEAD)
  if [[ $found != "$version" ]]; then fail "The version of this commit is $found and not $version."; fi
  # go:embed also takes files that Git does not know or ignores.
  changes=$(
    git status --porcelain --untracked-files=all
    git status --porcelain --untracked-files=all --ignored -- cmd/mediabox LICENSES
  )
  if [[ $changes ]]; then
    say "$changes"
    fail "Commit your changes first, and move other files away."
  fi
}

# The license of FFmpeg asks to say where its source is.
source_text() {
  local release archives
  release=built-$(sum_of internal/embedded/SHA256SUMS | cut -c 1-16)
  archives=$(sed -nE 's|^(ffmpeg\|zlib) .*/([^/ ]+) .*|  \2|p' build/sources.txt)
  cat <<END
mediabox $version contains FFmpeg and zlib. Their source is not changed, and is
attached to this release:

  https://github.com/$GH_REPO/releases/tag/$release

as these files:

$archives

The scripts of the build are in the source archive of the same release. How to
use a changed FFmpeg with this program:

  https://github.com/$GH_REPO/blob/$tag/docs/build.md#use-a-changed-ffmpeg
END
}

prepare() {
  check_tree
  if [[ $(ls -A "$folder") ]]; then fail "The folder is not empty."; fi
  if ((! $#)); then set -- all; fi
  local seconds target program archive
  seconds=$(git log -1 --format=%ct)
  VERSION=$version scripts/build-program.sh "$work/programs" "$@"
  for program in "$work"/programs/*/*; do
    target=$(basename "$(dirname "$program")")
    mkdir "$work/$target"
    cp -R "$program" LICENSE NOTICE LICENSES "$work/$target/"
    source_text >"$work/$target/SOURCE.txt"
    archive=$(archive_for "$target")
    python3 -I scripts/pack-program.py "$folder/$archive" "$seconds" "$work/$target"
    echo "$(sum_of "$folder/$archive")  $archive" >>"$folder/SHA256SUMS"
  done
  echo "The files of $tag:"
  cat "$folder/SHA256SUMS"
}

# --- test ---

# Prints the platform of this system. On Windows on arm64, Bash itself can be an amd64
# program and not know better, but GitHub does.
this_platform() {
  local system processor
  system=$(uname -s)
  processor=${RUNNER_ARCH:-$(uname -m)}
  case $system in
    Linux) system=linux ;;
    Darwin) system=darwin ;;
    MINGW* | MSYS*) system=windows ;;
  esac
  case $processor in
    X64 | x86_64) processor=amd64 ;;
    ARM64 | aarch64) processor=arm64 ;;
  esac
  echo "${system}_$processor"
}

# A second of silence, as a WAV file with 8000 samples of 8 bits.
wav() {
  printf 'RIFF\x64\x1f\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00'
  printf '\x40\x1f\x00\x00\x40\x1f\x00\x00\x01\x00\x08\x00data\x40\x1f\x00\x00'
  head -c 8000 /dev/zero | tr '\0' '\200'
}

# expect_result <pattern> <argument...>: the program has to give a document without an
# error that also has the pattern.
expect_result() {
  local output pattern
  local want=$1
  shift
  echo "mediabox $*"
  output=$("$program" "$@") || fail "It failed: $output"
  for pattern in '"error": ?null' "$want"; do
    if [[ ! $output =~ $pattern ]]; then fail "It gave another result, without $pattern: $output"; fi
  done
}

test_archive() {
  local platform archive want got program
  platform=$(this_platform)
  archive=$(archive_for "$platform")
  # Also refuses an empty one, which a mistake in a workflow could give.
  if [[ ${sums+set} ]]; then
    got=$(sum_of "$folder/SHA256SUMS")
    if [[ $got != "$sums" ]]; then fail "The checksum of SHA256SUMS is $got and not \"$sums\"."; fi
  fi
  if [[ ! -f $folder/$archive ]]; then fail "There is no $archive for this system."; fi
  want=$(awk -v name="$archive" '$2 == name { print $1 }' "$folder/SHA256SUMS")
  got=$(sum_of "$folder/$archive")
  if [[ $got != "$want" ]]; then fail "The checksum of $archive is $got and not \"$want\"."; fi
  program=./mediabox
  if [[ $platform == windows_* ]]; then
    program=./mediabox.exe
    # Git Bash has no unzip, and its own tar cannot read a .zip file. That of Windows can.
    "$SYSTEMROOT/System32/tar.exe" -xf "$folder/$archive" -C "$work"
  else
    tar -xzf "$folder/$archive" -C "$work"
  fi
  wav >"$work/silence.wav"
  # Not in a subshell, because Bash 3.2 goes on after one that failed.
  cd "$work"
  got=$("$program" --version)
  if [[ ${got%%$'\n'*} != "mediabox $version" ]]; then fail "--version says: $got"; fi
  # With the length of the sound, so that the program has read it.
  expect_result '"duration_seconds": ?1,.*"backend": ?"native"' probe --json --backend native silence.wav
  expect_result '"duration_seconds": ?1,.*"backend": ?"wazero"' probe --json --backend wazero silence.wav
  expect_result '"packets": ?\[[[:space:]]*\{"stream": ?0,' packets --json silence.wav
  echo "$archive works."
}

# --- publish ---

# Fails unless the folder has the archives of all platforms and their checksums, and
# nothing else. Sets want to a line for each file, as assets prints it.
check_folder() {
  local platform name names found sum sums=
  want=
  names=$(
    echo SHA256SUMS
    for platform in "${platforms[@]}"; do archive_for "${platform/\//_}"; done
  )
  names=$(sort <<<"$names")
  found=$(ls -A "$folder")
  if ! diff <(echo "$names") <(sort <<<"$found") >&2; then
    fail "The files in the folder are not those of the release, which are marked with <."
  fi
  while read -r name; do
    if [[ ! -f $folder/$name || -L $folder/$name ]]; then fail "$name is not a file."; fi
    sum=$(sum_of "$folder/$name")
    if [[ $name != SHA256SUMS ]]; then sums+="$sum  $name"$'\n'; fi
    want+="$name sha256:$sum uploaded $(wc -c <"$folder/$name" | tr -d ' ')"$'\n'
  done <<<"$names"
  want=${want%$'\n'}
  if ! diff <(printf %s "$sums") <(sort -k 2 "$folder/SHA256SUMS") >&2; then
    fail "SHA256SUMS does not have the checksums of the files."
  fi
}

check_tag() {
  local found
  found=$(gh api "repos/$GH_REPO/git/ref/tags/$tag" --jq '.object.type + " " + .object.sha') ||
    fail "GitHub did not say what the tag $tag points to."
  if [[ $found != "commit $commit" ]]; then fail "The tag $tag points to \"$found\" and not to the commit $commit."; fi
}

# Prints a line for each file of a release.
assets() {
  gh api --paginate "repos/$GH_REPO/releases/$1/assets?per_page=100" \
    --jq '.[] | "\(.name) \(.digest) \(.state) \(.size)"' | sort
}

publish() {
  if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then fail "The commit has to be a full one."; fi
  local want releases published drafts id got extra name newest latest url
  local missing=()
  check_folder
  check_tag

  releases=$(gh api --paginate "repos/$GH_REPO/releases?per_page=100" \
    --jq '.[] | "\(.tag_name) \(.draft) \(.id) \(.html_url)"')
  published=$(awk -v tag="$tag" '$1 == tag && $2 == "false" { print $3 }' <<<"$releases")
  drafts=$(awk -v tag="$tag" '$1 == tag && $2 == "true" { print $3, $4 }' <<<"$releases")
  if [[ $published ]]; then
    got=$(assets "$published")
    if ! diff <(cut -d ' ' -f 1,2 <<<"$want") <(cut -d ' ' -f 1,2 <<<"$got") >&2; then
      fail "The release $tag is published already with other files, and a release is never changed."
    fi
    echo "The release $tag is published already with these files."
    return
  elif [[ ! $drafts ]]; then
    fail "There is no draft of the release $tag. Run the workflow \"release-please\", which makes it."
  elif [[ $drafts == *$'\n'* ]]; then
    say "$drafts"
    fail "These are all drafts of the release $tag, because release-please was interrupted. Delete all but one by hand."
  fi
  id=${drafts%% *}

  got=$(assets "$id")
  extra=$(comm -13 <(cut -d ' ' -f 1 <<<"$want") <(cut -d ' ' -f 1 <<<"$got"))
  if [[ $extra ]]; then fail "The draft of $tag has files that do not belong to it. Delete them by hand: ${extra//$'\n'/ }"; fi
  while read -r name _; do
    if [[ $name ]]; then missing+=("$name"); fi
  done < <(comm -23 <(echo "$want") <(echo "$got"))
  if ((${#missing[@]})); then
    # It replaces a file that is damaged, or that an interrupted upload left.
    (cd "$folder" && gh release upload "$tag" --clobber -- "${missing[@]}")
  fi
  # What GitHub has now, and not what was sent.
  got=$(assets "$id")
  if ! diff <(echo "$want") <(echo "$got") >&2; then
    fail "The files of the draft are not those that were built, which are marked with <. Nothing was published."
  fi
  check_tag

  # An older version can be repaired after a newer one was published.
  newest=$(
    awk '$2 == "false" { print $1 }' <<<"$releases" | { grep -E "$version_tag" || true; }
    echo "$tag"
  )
  newest=$(sort -V <<<"$newest" | tail -n 1)
  latest=false
  if [[ $newest == "$tag" ]]; then latest=true; fi
  # release-please set the commit of the tag as the target. GitHub does not let the token
  # of a workflow publish a target whose workflows differ from those of main, such as after
  # a repair of them. The target has no other use, because the tag is there already.
  url=$(gh api --method PATCH "repos/$GH_REPO/releases/$id" -F draft=false -f "make_latest=$latest" \
    -f target_commitish=main \
    --jq 'select(.draft == false) | .html_url')
  if [[ ! $url ]]; then fail "GitHub did not publish the release $tag."; fi
  echo "Published $url"
}

work=$(mktemp -d)
# Windows cannot remove the current folder. It can also still hold a program that ran a
# moment ago, which is no reason to fail.
trap 'cd / && rm -rf "$work" || true' EXIT
case $mode in
  commit) find_commit ;;
  prepare)
    shift 3
    prepare "$@"
    ;;
  test) test_archive ;;
  publish) publish ;;
esac
