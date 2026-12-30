#!/usr/bin/env bash
# Builds the module and the native programs, for FFmpeg and for the hostile module of the tests.
#
#   build/build.sh                    all six programs
#   build/build.sh linux_amd64 ...    only these
#   build/build.sh --clean-check ...  builds again from nothing in another directory and compares
#
# JOBS limits the processor cores, at most 3 by default. Objects stay in .build/ for the next time.
set -euo pipefail
cd "$(dirname "$0")/.."

readonly all_targets=(linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64 windows_arm64)
# Docker refuses more than there are.
cores=$(nproc)
readonly jobs=$((${JOBS:-3} < cores ? ${JOBS:-3} : cores))

# Runs the build in the image, without a network or any rights, as the user who called it.
#   run_build <directory on the host> <directory in the container> <target>...
run_build() {
  local work=$1 inside=$2
  shift 2
  mkdir -p "$work"
  docker run --rm --init --network none --read-only --cap-drop ALL \
    --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
    --cpus "$jobs" --memory 6g --pids-limit 1024 \
    --tmpfs /tmp:exec,mode=1777,size=1g --env HOME=/tmp \
    --volume "$PWD/module:/src/module:ro" --volume "$PWD/host:/src/host:ro" \
    --volume "$PWD/build:/src/build:ro" --volume "$PWD/internal/hostile:/src/hostile:ro" \
    --volume "$work:$inside" --workdir "$inside" \
    mediabox-toolchain make --file /src/build/Makefile --jobs "$jobs" --no-print-directory --silent "$@"
}

clean_check=
if [[ ${1:-} == --clean-check ]]; then
  clean_check=1
  shift
fi
targets=("$@")
((${#targets[@]})) || targets=("${all_targets[@]}")
for target in "${targets[@]}"; do
  if [[ " ${all_targets[*]} " != *" $target "* ]]; then
    echo "unknown target: $target (known: ${all_targets[*]})" >&2
    exit 2
  fi
done

build/toolchain.sh

# Make does not see a new toolchain or other flags, so nothing made with the old ones may stay.
recipe=$(cat build/sources.txt build/toolchain.Dockerfile build/Makefile build/configure-ffmpeg.sh |
  sha256sum)
if [[ ! -f .build/work/recipe || $(<.build/work/recipe) != "$recipe" ]]; then
  rm -rf .build/work
  mkdir -p .build/work
  echo "$recipe" >.build/work/recipe
fi
run_build "$PWD/.build/work" /work "${targets[@]}"

if [[ $clean_check ]]; then
  mkdir -p .build
  again=$(mktemp -d "$PWD/.build/clean.XXXXXX")
  trap 'rm -rf "$again"' EXIT
  run_build "$again" "/other/$(basename "$again")" "${targets[@]}"
  for name in module "${targets[@]}"; do
    for kind in embedded hostile; do
      diff --recursive "$PWD/.build/work/out/$kind/$name" "$again/out/$kind/$name"
    done
  done
  echo "the clean build gave the same files: module ${targets[*]}"
fi

for name in module "${targets[@]}"; do
  for kind in embedded hostile; do
    mkdir -p "internal/$kind/files/$name"
    cp .build/work/out/"$kind/$name"/* "internal/$kind/files/$name/"
  done
done
