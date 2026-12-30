#!/usr/bin/env bash
# Checks the form of our own C code, and looks for mistakes with clang-tidy. Needs a build of
# linux_amd64 before, because it uses the headers that this makes.
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ ! -f .build/work/c/embedded/module_info.h ]]; then
  echo "run build/build.sh linux_amd64 first" >&2
  exit 1
fi

# Docker refuses more than there are.
cores=$(nproc)
readonly jobs=$((${JOBS:-3} < cores ? ${JOBS:-3} : cores))
docker run --rm --init --network none --read-only --cap-drop ALL \
  --security-opt no-new-privileges --user "$(id -u):$(id -g)" \
  --cpus "$jobs" --memory 4g --tmpfs /tmp:mode=1777,size=256m --env HOME=/tmp \
  --env JOBS="$jobs" \
  --volume "$PWD/module:/src/module:ro" --volume "$PWD/host:/src/host:ro" \
  --volume "$PWD/internal/hostile:/src/internal/hostile:ro" \
  --volume "$PWD/.clang-format:/src/.clang-format:ro" \
  --volume "$PWD/.clang-tidy:/src/.clang-tidy:ro" --volume "$PWD/build:/src/build:ro" \
  --volume "$PWD/.build/work:/work:ro" --workdir /src \
  mediabox-toolchain build/lint-inside.sh
