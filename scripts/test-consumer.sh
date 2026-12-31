#!/usr/bin/env bash
# Uses this checkout from another module, as a project would. That gets the built files
# with go generate, but from this checkout and not from the release. Then it is built for
# each platform and for a system without a native program, and runs here with both
# backends.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/platforms.sh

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
