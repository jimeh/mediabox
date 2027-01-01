#!/usr/bin/env bash
# test-media.sh [public] [flag of the test binary...]: tests mediabox with real
# media files, in a container without a network. Files that others made are never
# opened outside of it. Needs Docker and the built files.
#
#   scripts/test-media.sh                   the generated files
#   scripts/test-media.sh public            the published ones that have a license
#   scripts/test-media.sh -test.run=Facts   only some tests
#   scripts/test-media.sh -update           writes the facts to testmedia/facts
#
# The files are in $MEDIA, or in .build/media. Missing ones are made or
# downloaded. MEDIABOX_CHANGE_TIME and MEDIABOX_CHANGE_SEED are for the test with
# changed files, which writes what it finds to .build/found.
set -euo pipefail
cd "$(dirname "$0")/.."

media=${MEDIA:-$PWD/.build/media}
mkdir -p "$media" .build/found
media=$(cd "$media" && pwd)

scripts/image.sh mediabox-ffmpeg testmedia/ffmpeg.Dockerfile
if [[ ${1:-} == public ]]; then
  shift
  groups=(public)
  testmedia/public.sh "$media/public"
else
  groups=(files long hostile keys segments)
  for group in "${groups[@]}"; do
    testmedia/make.sh --missing "$media/$group" "$group"
  done
fi

binary=$(mktemp -d "$PWD/.build/test.XXXXXX")
trap 'rm -rf "$binary"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$binary/testmedia" ./testmedia

facts=ro
for flag in "$@"; do
  [[ $flag == *-update* ]] && facts=rw
done

# Runs the test binary in an image with some more options for Docker.
#   run <image> <option of docker>... -- <flag>...
run() {
  local image=$1 options=()
  shift
  while [[ $1 != -- ]]; do
    options+=("$1")
    shift
  done
  shift
  for group in "${groups[@]}"; do
    options+=(--volume "$media/$group:/media/$group:ro")
  done
  docker run --rm --init --platform linux/amd64 --network none --read-only --cap-drop ALL \
    --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
    --cpus "${CPUS:-2}" --memory 4g --memory-swap 4g --pids-limit 512 \
    --tmpfs /tmp:exec,mode=1777,size=1g \
    --volume "$binary:/test:ro" --volume "$PWD/testmedia:/testmedia:ro" \
    --volume "$PWD/go.mod:/go.mod:ro" \
    --volume "$PWD/internal/embedded/files:/internal/embedded/files:ro" \
    --volume "$PWD/internal/hostile/files:/internal/hostile/files:ro" \
    --volume "$PWD/testmedia/facts:/testmedia/facts:$facts" --volume "$PWD/.build/found:/found" \
    --env MEDIABOX_MEDIA=/media --env MEDIABOX_REQUIRE_BUILT=1 \
    --env MEDIABOX_FOUND=/found --env MEDIABOX_CHANGE_TIME --env MEDIABOX_CHANGE_SEED \
    "${options[@]}" --workdir /testmedia --entrypoint /test/testmedia "$image" "$@"
}

run mediabox-ffmpeg -- -test.timeout=10m "$@"
if [[ ${groups[0]} != public && $facts == ro ]]; then
  # The other image has nothing but ffprobe.
  run mediabox-testmedia -- -test.run='^TestIsolation$' -test.v
fi
