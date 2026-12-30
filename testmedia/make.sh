#!/bin/bash
# make.sh <folder> [name or group...]: makes the test files in the folder. The
# groups are files, long and hostile. Without a name it makes the first one.
# Needs Docker.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/download.sh"
mkdir -p "$1/downloads"
out=$(cd "$1" && pwd)
shift

[[ -n ${SKIP_IMAGE:-} ]] || docker build -q --platform linux/amd64 -t mediabox-testmedia "$here" >/dev/null

# Files that others published, which some recipes need.
while read -r sum name url; do
  [[ $sum = \#* ]] && continue
  download "$sum" "$out/downloads/$name" "$url"
done <"$here/downloads.txt"

exec docker run --rm --platform linux/amd64 --init --network none --cap-drop ALL --security-opt no-new-privileges \
  --user "$(id -u):$(id -g)" --cpus "${CPUS:-2}" --memory 4g --tmpfs /tmp:size=3g,mode=1777 \
  -v "$here:/testmedia:ro" -v "$out:/out" mediabox-testmedia python3 -B /testmedia/make.py /out /out/downloads "$@"
