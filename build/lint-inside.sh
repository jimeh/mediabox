#!/usr/bin/env bash
# The part of lint.sh that runs in the toolchain image.
set -euo pipefail
sdk=/opt/wasi-sdk/bin

$sdk/clang-format --dry-run --Werror module/*.c module/*.h host/*.c internal/hostile/*.c

warnings=(-Wall -Wextra -Werror)
printf '%s\0' module/*.c internal/hostile/*.c |
  xargs -0 -P "$JOBS" -I{} $sdk/clang-tidy --quiet {} -- \
    --target=wasm32-wasip1 -std=c17 "${warnings[@]}" -I/work/ffmpeg -isystem /opt/ffmpeg

# The native program is checked as the one for linux_amd64.
libc=/opt/zig/lib/libc/include
$sdk/clang-tidy --quiet host/main.c -- --target=x86_64-linux-musl -std=gnu17 "${warnings[@]}" \
  -Wno-unused-parameter -DWASM_RT_MAX_CALL_STACK_DEPTH=1000 --sysroot=/nonexistent \
  -isystem /work/c/embedded -isystem /opt/wabt/share/wabt/wasm2c -isystem /opt/wabt/include \
  -isystem $libc/x86_64-linux-musl -isystem $libc/generic-musl \
  -isystem $libc/x86-linux-any -isystem $libc/any-linux-any
