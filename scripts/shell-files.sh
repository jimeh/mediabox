#!/usr/bin/env bash
# Runs a command with the names of all shell scripts.
set -euo pipefail
cd "$(dirname "$0")/.."

files=()
while IFS= read -r file; do
  # Git still lists a file that was deleted but not committed.
  if [[ -f $file ]]; then files+=("$file"); fi
done < <(git ls-files --cached --others --exclude-standard -- '*.sh')
"$@" "${files[@]}"
