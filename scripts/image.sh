#!/usr/bin/env bash
# image.sh <name> <Dockerfile> [file...]: builds a Docker image from its
# Dockerfile, whose folder is the context. The other files are those that it
# copies. An image that was made from the same files is used again, also if it was
# loaded from an archive and Docker does not have its layers in the build cache.
set -euo pipefail

name=$1
shift
inputs=$(cat "$@" | sha256sum | cut -d ' ' -f 1)
found=$(docker image inspect --format '{{index .Config.Labels "inputs"}}' "$name" 2>/dev/null || true)
if [[ $found != "$inputs" ]]; then
  docker build --quiet --platform linux/amd64 --label "inputs=$inputs" --tag "$name" \
    --file "$1" "$(dirname "$1")" >/dev/null
fi
