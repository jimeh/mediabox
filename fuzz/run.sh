#!/usr/bin/env bash
# The part of scripts/test-c.sh that runs in the image mediabox-fuzz.
set -euo pipefail

readonly seconds=${MEDIABOX_FUZZ_TIME:-60}
# Nothing here is meant to free its memory, because each process of the module does one job.
export ASAN_OPTIONS=detect_leaks=0
# The fuzzer itself is not careful in its signal handler. It would also wait at each exit.
export TSAN_OPTIONS=halt_on_error=1:report_signal_unsafe=0:atexit_sleep_ms=0

make --directory build --file /src/fuzz/Makefile --jobs 2 --no-print-directory --silent
rm -rf seeds logs profiles
mkdir -p seeds logs profiles found corpus
python3 -I /src/fuzz/seeds.py seeds

# The second build of the host has the same inputs.
inputs_of() { echo "${1%-thread}"; }

# start <fuzzer> <flag or file>...
start() {
  local fuzzer=$1
  shift
  # Threads of the fuzzer would be lost when it forks for the host, so nothing checks its memory.
  "build/$fuzzer" -rss_limit_mb=0 -timeout=20 -artifact_prefix="found/$fuzzer-" "$@"
}

if (($#)); then
  start "$@"
  exit
fi

clang-format --dry-run --Werror /src/fuzz/*.c

fuzzers=(host host-thread fragments keys segment)
declare -A running
for fuzzer in "${fuzzers[@]}"; do
  inputs=$(inputs_of "$fuzzer")
  mkdir -p "corpus/$fuzzer"
  start "$fuzzer" -max_total_time="$seconds" "corpus/$fuzzer" "seeds/$inputs" \
    >"logs/$fuzzer.txt" 2>&1 &
  running[$fuzzer]=$!
done

failed=0
for fuzzer in "${fuzzers[@]}"; do
  if wait "${running[$fuzzer]}"; then
    echo "$fuzzer: no fault, $(tail -n 1 "logs/$fuzzer.txt")"
    continue
  fi
  failed=1
  if [[ ${CI:-} ]]; then
    # It can be a fault in a program that is in use, and everybody can read this log.
    echo "$fuzzer: FAILED. The details are not shown in CI. To look for the fault on your computer:"
    echo "  MEDIABOX_FUZZ_TIME=600 mise run test:c"
  else
    grep -v -E '^#[0-9]+[[:space:]]+(NEW|REDUCE|pulse)' "logs/$fuzzer.txt" | tail -n 80
    echo "$fuzzer: FAILED. The whole log is .build/fuzz/logs/$fuzzer.txt, and the input is in .build/fuzz/found"
  fi
done
((failed)) && exit 1

# A fuzzer that stops at a check in front of the code would never find anything in it.
for fuzzer in "${fuzzers[@]}"; do
  [[ $fuzzer == *-thread ]] && continue
  if ! LLVM_PROFILE_FILE=profiles/$fuzzer-%m.profraw start "$fuzzer-coverage" -runs=0 \
    "seeds/$fuzzer" "corpus/$fuzzer" >"logs/$fuzzer-coverage.txt" 2>&1; then
    echo "$fuzzer: FAILED while it measured the coverage, see .build/fuzz/logs/$fuzzer-coverage.txt"
    failed=1
    continue
  fi
  llvm-profdata merge "profiles/$fuzzer"-*.profraw -o "profiles/$fuzzer"
  report=(llvm-cov report "build/$fuzzer-coverage" -instr-profile="profiles/$fuzzer"
    -ignore-filename-regex='^/(src/fuzz|opt)/')
  # The columns are for the regions, the functions and the lines: all, those that did not run, percent.
  "${report[@]}" | awk -v fuzzer="$fuzzer" '
    $1 ~ /\.c$/ { print fuzzer ": " $10 " of the lines of " $1 " ran, and " $5 - $6 " of " $5 " functions"; files++; missed += $6 }
    END { exit !files || missed }' || {
    echo "$fuzzer: FAILED, because some functions never ran:"
    "${report[@]}" --show-functions /src | awk '$7 == "0.00%" && $5 { print "  " $1 }'
    failed=1
  }
done
exit "$failed"
