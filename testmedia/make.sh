#!/bin/bash
# make.sh [--missing] <folder> [name or group...]: makes the test files in the
# folder. The groups are files, long, hostile, keys and segments. Without a name it
# makes the first one. With --missing, files that are there already stay as they are.
# Needs Docker.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=testmedia/download.sh
. "$here/download.sh"
missing=()
if [[ $1 = --missing ]]; then
  missing=("$1")
  shift
fi
mkdir -p "$1/downloads"
out=$(cd "$1" && pwd)
shift

"$here/../scripts/image.sh" mediabox-testmedia "$here/Dockerfile"

# Files that others published, which some recipes need.
while read -r sum name url; do
  [[ $sum = \#* ]] && continue
  download "$sum" "$out/downloads/$name" "$url"
done <"$here/downloads.txt"

exec docker run --rm --platform linux/amd64 --init --network none --cap-drop ALL --security-opt no-new-privileges \
  --user "$(id -u):$(id -g)" --cpus "${CPUS:-2}" --memory 4g --tmpfs /tmp:size=3g,mode=1777 \
  -v "$here:/testmedia:ro" -v "$out:/out" mediabox-testmedia python3 -B /testmedia/make.py /out /out/downloads "${missing[@]}" "$@"
