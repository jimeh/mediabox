#!/usr/bin/env bash
# Makes the GitHub release of the built files, for the current commit. cmd/fetch
# downloads them from there. The tag comes from their checksums, so a release never
# has to change.
#
#   scripts/release-files.sh check-new          only fails if the release exists, or its
#                                               tag at another commit
#   scripts/release-files.sh missing            prints the commit of the version that is
#                                               about to be made if its release is not there,
#                                               and otherwise nothing
#   scripts/release-files.sh check-released     prints that commit if the release is there,
#                                               and fails if not. Prints nothing if no
#                                               version is about to be made
#   scripts/release-files.sh prepare <folder>   puts all files of the release into a new
#                                               or empty folder, and needs no gh
#   scripts/release-files.sh publish <folder>   makes the tag and the release with them
#
# Only the workflow "Release built files" publishes. It attests the files between the last
# two steps. All but prepare need gh, and GH_TOKEN has to be a token that can read, or
# write for publish.
set -euo pipefail

mode=${1:-}
case $mode:$# in
  check-new:1 | missing:1 | check-released:1) ;;
  prepare:2 | publish:2)
    folder=$2
    if [[ $folder != /* ]]; then folder=$PWD/$folder; fi
    ;;
  *)
    echo "usage: scripts/release-files.sh check-new | missing | check-released | prepare <folder> | publish <folder>" >&2
    exit 2
    ;;
esac
cd "$(dirname "$0")/.."

readonly sums=internal/embedded/SHA256SUMS
# Where cmd/fetch looks for the release, and the name that internal/embedded gives it.
export GH_REPO=jimeh/mediabox
tag=built-$(sha256sum <"$sums" | cut -c 1-16)
commit=$(git rev-parse HEAD)

# Prints what the tag points to, or nothing if there is none.
tagged() {
  local answer
  if answer=$(gh api "repos/$GH_REPO/git/ref/tags/$tag" --jq '.object.type + " " + .object.sha' 2>&1); then
    echo "$answer"
  elif [[ $answer != *"(HTTP 404)"* ]]; then
    echo "$answer" >&2
    return 1
  fi
}

# Stops if there is such a release, or if the tag is at another commit. A tag at this
# one is what a run leaves that failed after it made the tag. Only a token that can
# write sees drafts, so check-new does not find them in the workflow. Sets found to
# what the tag points to, or to nothing.
check_new() {
  local releases
  releases=$(gh api --paginate "repos/$GH_REPO/releases?per_page=100" \
    --jq ".[] | select(.tag_name == \"$tag\") | if .draft then \"draft\" else \"release\" end")
  if [[ $releases == *release* ]]; then
    echo "The release $tag exists already, and a release is never changed." >&2
    return 1
  elif [[ $releases ]]; then
    echo "There is a draft of the release $tag, which an interrupted run left. Delete it by hand first." >&2
    return 1
  fi
  found=$(tagged)
  if [[ $found && $found != "commit $commit" ]]; then
    echo "The tag $tag exists already, but at \"$found\" and not at the commit $commit." >&2
    return 1
  fi
}

# Sets version to the commit that release-please makes the next version of, or to nothing if
# none waits. That is the merge of its pull request, which has this label until the version
# is made. It can be older or newer than the current commit. Sets released if the built files
# of that commit are released.
find_version() {
  local name
  released=
  # With --label, gh would search, and the index of that can be behind.
  version=$(gh pr list --base main --state merged --limit 200 --json labels,mergeCommit \
    --jq '.[] | select(any(.labels[]; .name == "autorelease: pending")) | .mergeCommit.oid')
  if [[ ! $version ]]; then
    echo "No version waits to be made." >&2
    return
  elif [[ $version == *$'\n'* ]]; then
    echo "More than one merged pull request has the label \"autorelease: pending\". See docs/build.md, \"When a release fails\"." >&2
    return 1
  fi
  name=built-$(git show "$version:$sums" | sha256sum | cut -c 1-16)
  # Looks where cmd/fetch does. A release is only published with all of its files, so one of
  # them is enough.
  if curl -fsSL --retry 2 "https://github.com/$GH_REPO/releases/download/$name/SHA256SUMS" |
    cmp - <(git show "$version:$sums") >&2; then
    released=yes
    echo "The built files of the commit $version are released as $name." >&2
  else
    echo "The built files of the commit $version are not released as $name." >&2
  fi
}

# The release is for the commit, whose build scripts and lists have to be these.
check_committed() {
  if ! git diff --quiet HEAD -- "$sums" cmd/fetch/assets.txt module host build; then
    echo "Commit your changes first." >&2
    return 1
  fi
}

# Prints the name, address and SHA-256 of the source archives in the release.
sources() {
  local name url sum
  while read -r name _ url sum; do
    if [[ $name == ffmpeg || $name == zlib ]]; then echo "${url##*/} $url $sum"; fi
  done <build/sources.txt
}

# Fails unless the folder has all files of the release with their checksums, and
# nothing else.
check_folder() {
  local want got file name sum
  want=$(
    echo "$(sha256sum <"$sums" | cut -c 1-64)  SHA256SUMS"
    while read -r file name; do
      sum=$(grep -F "  internal/embedded/files/$file" "$sums" | cut -c 1-64)
      echo "$sum  $name"
    done <cmd/fetch/assets.txt
    while read -r name _ sum; do echo "$sum  $name"; done < <(sources)
  )
  got=$(
    shopt -s dotglob nullglob
    cd "$folder" || exit
    for name in *; do
      sum="not a file"
      if [[ -f $name && ! -L $name ]]; then sum=$(sha256sum <"$name" | cut -c 1-64); fi
      echo "$sum  $name"
    done
  )
  if ! diff <(sort <<<"$want") <(sort <<<"$got") >&2; then
    echo "The files in the folder are not those of the release, which are marked with <." >&2
    return 1
  fi
}

prepare() {
  build/sums.sh --check
  check_committed
  mkdir -p "$folder"
  if [[ $(ls -A "$folder") ]]; then
    echo "The folder is not empty." >&2
    return 1
  fi
  local file name url
  cp "$sums" "$folder/"
  while read -r file name; do
    cp "internal/embedded/files/$file" "$folder/$name"
  done <cmd/fetch/assets.txt
  while read -r name url _; do
    curl -fsSL --retry 2 -o "$folder/$name" "$url"
  done < <(sources)
  check_folder
  echo "The files of the release $tag, for the commit $commit:"
  (cd "$folder" && wc -c -- *)
}

publish() {
  check_committed
  check_folder
  local notes
  # GitHub keeps line breaks, so each paragraph is one line.
  notes=$(
    cat <<END
The WebAssembly module of mediabox and the native programs that are made from it, built from the commit $commit. The command \`go run github.com/jimeh/mediabox/cmd/fetch\` downloads them if they are those of its version. This is not a version of the Go package.

They contain FFmpeg, which is used under the LGPL 2.1 or later, and other works. NOTICE lists them all, and the folder LICENSES has the texts. The source of FFmpeg and zlib is attached. NOTICE, LICENSES and the scripts of the build are in the source archive of this tag.
END
  )
  check_new
  # A release would use a tag that is there and ignore the commit that it was given. This
  # call only creates, so it fails if somebody has made the tag since it was looked for.
  if [[ ! $found ]]; then
    gh api --silent "repos/$GH_REPO/git/refs" -f ref="refs/tags/$tag" -f sha="$commit"
  fi
  # A prerelease, because tools such as mise would otherwise list it as a version, and
  # could install it as the newest one.
  gh release create "$tag" --verify-tag --prerelease --latest=false --title "Built files ${tag#built-}" --notes "$notes" \
    "$folder"/*
}

case $mode in
  check-new)
    check_new
    echo "$tag is new"
    ;;
  missing)
    find_version
    if [[ ! $released ]]; then echo "$version"; fi
    ;;
  check-released)
    find_version
    if [[ $version && ! $released ]]; then
      echo "So this version cannot be made. See docs/build.md, \"When a release fails\"." >&2
      exit 1
    fi
    echo "$version"
    ;;
  prepare) prepare ;;
  publish) publish ;;
esac
