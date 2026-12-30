#!/usr/bin/env bash
# Writes the small test modules again from their text. Needs the image that
# build/toolchain.sh makes. MEDIABOX_TOOLCHAIN names another one with wat2wasm.
set -euo pipefail
cd "$(dirname "$0")/.."

image=${MEDIABOX_TOOLCHAIN:-mediabox-toolchain}
for text in internal/testbed/*.wat; do
  # wat2wasm only reads and writes files.
  # shellcheck disable=SC2016 # The shell in the container expands it.
  docker run --rm --interactive --network none --cpus 1 "$image" sh -c '
    cat >/tmp/in.wat
    PATH=$PATH:/opt/wabt/bin wat2wasm /tmp/in.wat -o /tmp/out.wasm
    cat /tmp/out.wasm' <"$text" >"${text%.wat}.wasm.tmp"
  mv "${text%.wat}.wasm.tmp" "${text%.wat}.wasm"
done
