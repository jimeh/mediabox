#!/usr/bin/env bash
# release-files.sh [--check-new|--dry-run]: makes the GitHub release of the built
# files, for the current commit. cmd/fetch downloads them from there. The tag comes
# from their checksums, so a release never has to change.
#
#   scripts/release-files.sh --check-new   only fails if the release or its tag exists
#   scripts/release-files.sh --dry-run     does everything except what needs gh
#   scripts/release-files.sh               makes the release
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

# Fails unless GitHub says that there is no such thing.
#   absent <path in the API of the repository>
absent() {
  local answer
  if answer=$(gh api --silent "repos/$GH_REPO/$1" 2>&1); then
    echo "$tag exists already, and a release is never changed." >&2
    return 1
  elif [[ $answer != *"(HTTP 404)"* ]]; then
    echo "$answer" >&2
    return 1
  fi
}

check_new() {
  absent "releases/tags/$tag"
  # A release would use a tag that is there, and not the current commit.
  absent "git/ref/tags/$tag"
}

if [[ $mode == --check-new ]]; then
  check_new
  echo "$tag is new"
  exit
fi

build/sums.sh --check
# The release is for the commit, whose build scripts and list have to be these.
if ! git diff --quiet HEAD -- "$sums" module host build; then
  echo "Commit your changes first." >&2
  exit 1
fi
commit=$(git rev-parse HEAD)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/assets"
cp "$sums" "$work/assets/"
# The names are those of assetName in cmd/fetch.
cp internal/embedded/files/module/mediabox.wasm.gz "$work/assets/"
for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64; do
  ending=gz
  if [[ $target == windows_* ]]; then ending=exe.gz; fi
  cp "internal/embedded/files/$target/mediabox.$ending" "$work/assets/mediabox_$target.$ending"
done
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
gh release create "$tag" --target "$commit" --latest=false --title "$title" --notes-file "$work/notes.md" \
  "$work"/assets/*
