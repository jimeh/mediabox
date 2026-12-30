#!/usr/bin/env bash
# files.sh <pattern> <command...>: runs a command with the names of all files that
# match a pattern of Git, such as '*.sh'.
set -euo pipefail
cd "$(dirname "$0")/.."

pattern=$1
shift
files=()
while IFS= read -r file; do
  # Git still lists a file that was deleted but not committed.
  if [[ -f $file ]]; then files+=("$file"); fi
done < <(git ls-files --cached --others --exclude-standard -- "$pattern")
"$@" "${files[@]}"
