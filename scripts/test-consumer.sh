#!/usr/bin/env bash
# test-consumer.sh [target...]: uses this checkout from another module, as a
# project would. That gets the built files with go generate, but from this
# checkout and not from the release. Then it is built for each target and for a
# system without a native program, and runs here with both backends.
#
# The targets are those of build/build.sh, and all six by default. The one of this
# system has to be among them.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/platforms.sh

if (($#)); then
  platforms=("${@/_//}")
fi
here=$(go env GOOS)/$(go env GOARCH)
if [[ " ${platforms[*]} " != *" $here "* ]]; then
  echo "The program has to run here, so ${here/\//_} has to be one of the targets." >&2
  exit 2
fi

root=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/media"
cp scripts/consumer/main.go.txt "$work/main.go"
cat >"$work/media/media.go" <<END
// Package media has the built files of mediabox.
package media

//go:generate go run github.com/jimeh/mediabox/cmd/fetch -platforms $(
  IFS=,
  echo "${platforms[*]}"
) -from \$BUILT_FILES
END

cd "$work"
export GOWORK=off GOFLAGS=
go mod init example.com/consumer 2>/dev/null
go mod edit -require github.com/jimeh/mediabox@v0.0.0 -replace "github.com/jimeh/mediabox=$root"
BUILT_FILES=$root/internal/embedded/files go generate ./...
go mod tidy
for platform in "${platforms[@]}" freebsd/amd64; do
  program=$work/consumer-${platform/\//-}
  GOOS=${platform%/*} GOARCH=${platform#*/} go build -o "$program" .
  echo "$platform: the program has $(wc -c <"$program" | tr -d ' ') bytes"
done
go run .
