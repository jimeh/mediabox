#!/usr/bin/env bash
# Makes the image with the build tools, tag mediabox-toolchain, if it is not
# there.
set -euo pipefail
cd "$(dirname "$0")"

../scripts/image.sh mediabox-toolchain toolchain.Dockerfile sources.txt
