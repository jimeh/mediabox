#!/bin/bash
# public.sh [--without-license] <folder>: downloads the files of public.txt into
# the folder, and checks that they are still the same. Files that state no
# license are left out unless the option is given.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=testmedia/download.sh
. "$here/download.sh"
all=
if [[ $1 = --without-license ]]; then
  all=1
  shift
fi
mkdir -p "$1"
running=0
while read -r sum license name url; do
  [[ $sum = \#* || (-z $all && $license = none) ]] && continue
  if ((running++ >= 6)); then
    wait -n
  fi
  download "$sum" "$1/$name" "$url" &
done <"$here/public.txt"
while ((running-- > 0)); do
  wait -n || { [[ $? = 127 ]] && break || exit 1; }
done
