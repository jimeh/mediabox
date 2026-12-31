#!/usr/bin/env bash
# test-c.sh [fuzzer flag...]: tests our own C code with sanitizers and fuzzing, in a
# container without a network. Needs Docker, but not the built files. fuzz/README.md
# describes it.
#
#   scripts/test-c.sh                              everything
#   scripts/test-c.sh fragments found/fragments-1  one fuzzer with a file that it found
#   scripts/test-c.sh host -max_total_time=600 seeds/host
#                                                  one fuzzer with other flags of libFuzzer
#
# Each fuzzer runs for $MEDIABOX_FUZZ_TIME seconds. Everything is kept in .build/fuzz,
# which is where the names of files start. CPUS limits the processor cores, 2 by default.
set -euo pipefail
cd "$(dirname "$0")/.."

scripts/image.sh mediabox-fuzz build/fuzz.Dockerfile build/sources.txt

# Make does not see new compilers, sources of others or flags. What was found stays.
recipe=$(cat build/fuzz.Dockerfile build/sources.txt fuzz/Makefile | sha256sum)
if [[ ! -f .build/fuzz/build/recipe || $(<.build/fuzz/build/recipe) != "$recipe" ]]; then
  rm -rf .build/fuzz/build
  mkdir -p .build/fuzz/build
  echo "$recipe" >.build/fuzz/build/recipe
fi

# ThreadSanitizer has to turn off random addresses, which the system calls that Docker allows
# do not include. Only our own code runs here, with files that are made here.
docker run --rm --init --platform linux/amd64 --network none --read-only --cap-drop ALL \
  --security-opt no-new-privileges --security-opt seccomp=unconfined \
  --user "$(id -u):$(id -g)" --cpus "${CPUS:-2}" --memory 4g --memory-swap 4g --pids-limit 512 \
  --tmpfs /tmp:exec,mode=1777,size=256m --env HOME=/tmp --env CI --env MEDIABOX_FUZZ_TIME \
  --volume "$PWD/module:/src/module:ro" --volume "$PWD/host:/src/host:ro" \
  --volume "$PWD/build:/src/build:ro" --volume "$PWD/fuzz:/src/fuzz:ro" \
  --volume "$PWD/internal/testbed:/src/internal/testbed:ro" \
  --volume "$PWD/.clang-format:/src/.clang-format:ro" \
  --volume "$PWD/.build/fuzz:/work" --workdir /work \
  mediabox-fuzz /src/fuzz/run.sh "$@"
