#!/usr/bin/env bash
# Makes the local branch dist/<commit> for the current commit: one commit on top
# of it that adds the built files, and the source of FFmpeg and zlib that they
# were built from. Then it uses that commit from another module, as a consumer
# would. Pushes nothing.
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -n $(git status --porcelain) ]]; then
  echo "Commit your changes first." >&2
  exit 1
fi
build/sums.sh --check
commit=$(git rev-parse HEAD)
branch=dist/$commit
work=$(mktemp -d)
trap 'git worktree remove --force "$work/tree" 2>/dev/null || true; chmod -R u+w "$work"; rm -rf "$work"' EXIT

git worktree add --quiet --detach "$work/tree" "$commit"
cp -R internal/embedded/files "$work/tree/internal/embedded/"
mkdir "$work/tree/sources"
while read -r name _ url sum; do
  [[ $name = ffmpeg || $name = zlib ]] || continue
  file=$work/tree/sources/${url##*/}
  curl -fsSL --retry 2 -o "$file" "$url"
  echo "$sum  $file" | sha256sum -c --quiet -
done <build/sources.txt
# A module of its own, so that Go does not download it with the package.
printf '%s\n' '// The source of FFmpeg and zlib, for whoever wants to build the programs again.' \
  'module github.com/jimeh/mediabox/sources' '' 'go 1.27' >"$work/tree/sources/go.mod"
(
  cd "$work/tree"
  git add --force internal/embedded/files sources
  git commit --quiet -m "build: add the built files of ${commit:0:12}"
)
built=$(cd "$work/tree" && git rev-parse HEAD)
git branch --force "$branch" "$built"

# The consumer gets the module from this repository instead of GitHub, but
# otherwise in the same way, also with what Go leaves out of a module.
mkdir "$work/consumer"
cp scripts/consumer/main.go.txt "$work/consumer/main.go"
repository=$PWD
(
  cd "$work/consumer"
  export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$repository.insteadOf" \
    GIT_CONFIG_VALUE_0=https://github.com/jimeh/mediabox
  export GOPRIVATE=github.com/jimeh/mediabox CGO_ENABLED=0 GOMODCACHE=$work/modules GOFLAGS=-modcacherw
  go mod init example.com/consumer 2>/dev/null
  go get "github.com/jimeh/mediabox@$built"
  for platform in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
    GOOS=${platform%/*} GOARCH=${platform#*/} go build -o "$work/consumer-${platform//\//-}" .
    wc -c <"$work/consumer-${platform//\//-}" | sed "s#^#$platform: bytes of the program: #"
  done
  go run .
  if [[ -e $work/modules/github.com/jimeh/mediabox@$(go list -m -f '{{.Version}}' github.com/jimeh/mediabox)/sources ]]; then
    echo "The sources are in the module that a consumer downloads." >&2
    exit 1
  fi
)
echo "$branch is ready, its commit is $built"
