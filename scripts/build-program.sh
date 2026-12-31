#!/usr/bin/env bash
# build-program.sh <folder> [platform...]: builds the program mediabox, with the module
# and the native program of its platform in it, into <folder>/<goos>_<goarch>. The
# platforms are those of build/build.sh, such as linux_amd64. It is that of this system by
# default, and "all" stands for all six.
#
#   BUILT_FILES   a folder with the built files, such as internal/embedded/files after a
#                 build. By default they are downloaded from their release
#   VERSION       what "mediabox --version" says. By default a name with the commit
#
# cmd/fetch gets the built files, and checks them in both cases. The same commit, version
# and Go give the same bytes. Needs no Docker.
set -euo pipefail

if ((! $#)); then
  echo "usage: scripts/build-program.sh <folder> [platform...]" >&2
  exit 2
fi
mkdir -p "$1"
folder=$(cd "$1" && pwd)
shift
from=()
if [[ ${BUILT_FILES:-} ]]; then from=(-from "$(cd "$BUILT_FILES" && pwd)"); fi
cd "$(dirname "$0")/.."
source scripts/platforms.sh

# Settings of the user would change the program, or build cmd/fetch for another system.
# GOENV is the file of "go env -w".
unset GOOS GOARCH
export GOENV=off GOFLAGS='' GOWORK=off GOEXPERIMENT='' GOAMD64=v1 GOARM64=v8.0

if ((! $#)); then
  platforms=("$(go env GOHOSTOS)/$(go env GOHOSTARCH)")
elif [[ $* != all ]]; then
  known=" ${platforms[*]} "
  platforms=()
  for name in "$@"; do
    if [[ $known != *" ${name/_//} "* ]]; then
      echo "\"$name\" is not a platform. They are all, or some of:${known//\//_}" >&2
      exit 2
    fi
    platforms+=("${name/_//}")
  done
fi

# Not a number, so that nobody takes it for a release.
version=${VERSION:-development-$(git describe --always --dirty --exclude='*')}
if [[ ! $version =~ ^[0-9A-Za-z.+-]+$ ]]; then
  echo "\"$version\" cannot be a version." >&2
  exit 2
fi

# go:embed would take any other file too, also one that Git ignores.
others=$(find cmd/mediabox/files -mindepth 1 ! -path cmd/mediabox/files/README.txt)
if [[ $others ]]; then
  echo "Move these away, because they would get into the program: $others" >&2
  exit 1
fi

# In the checkout, so that the paths in the overlay are relative. Go for Windows does not
# know the absolute ones of Bash.
mkdir -p .build
work=$(mktemp -d .build/program.XXXXXX)
trap 'rm -rf "$work"' EXIT
mkdir "$work/files"
go build -o "$work/fetch" ./cmd/fetch
list=$(
  IFS=,
  echo "${platforms[*]}"
)
# It writes into the current folder, and also Go files that are not used here. Without
# "exit", Bash 3.2 goes on after a subshell that failed.
(cd "$work/files" && ../fetch -package files -platforms "$list" ${from[@]+"${from[@]}"}) || exit 1

for platform in "${platforms[@]}"; do
  target=${platform/\//_}
  suffix=
  if [[ $platform == windows/* ]]; then suffix=.exe; fi
  # go:embed sees these files in the folder of the package, without a copy there that a
  # later build could take by mistake.
  overlay=$work/$target.json
  {
    echo '{"Replace": {'
    echo "  \"cmd/mediabox/files/module/mediabox.wasm.gz\": \"$work/files/module/mediabox.wasm.gz\","
    echo "  \"cmd/mediabox/files/$target/mediabox$suffix.gz\": \"$work/files/$target/mediabox$suffix.gz\""
    echo '}}'
  } >"$overlay"
  program=$folder/$target/mediabox$suffix
  mkdir -p "${program%/*}"
  GOOS=${platform%/*} GOARCH=${platform#*/} go build -trimpath -buildvcs=false -overlay "$overlay" \
    -ldflags "-s -w -X main.version=$version" -o "$program" ./cmd/mediabox
  echo "$target: mediabox $version has $(wc -c <"$program" | tr -d ' ') bytes"
done
