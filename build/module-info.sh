#!/usr/bin/env bash
# Writes what the native program has to know about its module, as a C header.
#   module-info.sh <module> <file with the version of FFmpeg>
set -euo pipefail

digest=$(sha256sum "$1" | cut -d ' ' -f 1 | sed 's/../0x&, /g')
pages=$(wasm-objdump --details --section Memory "$1" | sed -n 's/.* initial=\([0-9]*\) .*/\1/p')
version=$(<"$2")
[[ $pages && ${#version} -gt 0 && ${#version} -le 32 ]]

cat <<END
#define MODULE_SHA256 ${digest%, }
#define MODULE_PAGES $pages
#define FFMPEG_VERSION "$version"
END
