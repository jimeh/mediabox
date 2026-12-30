#!/usr/bin/env bash
# release-files.sh [--check-new|--dry-run]: makes the GitHub release of the built
# files, for the current commit. cmd/fetch downloads them from there. The tag comes
# from their checksums, so a release never has to change.
#
#   scripts/release-files.sh --check-new   only fails if the release exists, or its
#                                          tag at another commit
#   scripts/release-files.sh --dry-run     does everything except what needs gh
#   scripts/release-files.sh               makes the tag and the release
#
# The workflow "Release built files" is what makes a release. GH_TOKEN has to be a
# token that can.
set -euo pipefail
cd "$(dirname "$0")/.."

mode=${1:-}
if (($# > 1)) || [[ $mode != '' && $mode != --check-new && $mode != --dry-run ]]; then
  echo "usage: scripts/release-files.sh [--check-new|--dry-run]" >&2
  exit 2
fi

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
# write sees drafts, so --check-new does not find them in the workflow. Sets found to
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

if [[ $mode == --check-new ]]; then
  check_new
  echo "$tag is new"
  exit
fi

build/sums.sh --check
# The release is for the commit, whose build scripts and lists have to be these.
if ! git diff --quiet HEAD -- "$sums" cmd/fetch/assets.txt module host build; then
  echo "Commit your changes first." >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/assets"
cp "$sums" "$work/assets/"
while read -r file name; do
  cp "internal/embedded/files/$file" "$work/assets/$name"
done <cmd/fetch/assets.txt
for wanted in ffmpeg zlib; do
  read -r _ _ url sum < <(grep "^$wanted " build/sources.txt)
  file=$work/assets/${url##*/}
  curl -fsSL --retry 2 -o "$file" "$url"
  echo "$sum  $file" | sha256sum -c --quiet -
done

title="Built files ${tag#built-}"
# GitHub keeps line breaks, so each paragraph is one line.
cat >"$work/notes.md" <<END
The WebAssembly module of mediabox and the native programs that are made from it, built from the commit $commit. The command \`go run github.com/jimeh/mediabox/cmd/fetch\` downloads them if they are those of its version. This is not a version of the Go package.

They contain FFmpeg, which is used under the LGPL 2.1 or later, and other works. NOTICE lists them all, and the folder LICENSES has the texts. The source of FFmpeg and zlib is attached. NOTICE, LICENSES and the scripts of the build are in the source archive of this tag.
END

if [[ $mode == --dry-run ]]; then
  echo "$tag would be a release with the title \"$title\", for the commit $commit"
  echo
  cat "$work/notes.md"
  echo
  (cd "$work/assets" && wc -c -- *)
  exit
fi

check_new
# A release would use a tag that is there and ignore the commit that it was given. This
# call only creates, so it fails if somebody has made the tag since it was looked for.
if [[ ! $found ]]; then
  gh api --silent "repos/$GH_REPO/git/refs" -f ref="refs/tags/$tag" -f sha="$commit"
fi
gh release create "$tag" --verify-tag --latest=false --title "$title" --notes-file "$work/notes.md" \
  "$work"/assets/*
