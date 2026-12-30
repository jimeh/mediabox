#!/usr/bin/env bash
# staged.sh <command...>: runs a command in a copy of what is staged. For checks
# in the pre-commit hook that read more than the staged files, because Lefthook
# only hides changes that are not staged in those.
set -euo pipefail
cd "$(dirname "$0")/.."

# Always the same folder for a command, so that the caches of the linters work.
copy=$PWD/.build/staged/${1##*/}
rm -rf "$copy"
trap 'rm -rf "$copy"' EXIT
mkdir -p "$copy"
# Not checkout-index, which also writes files that "git add -N" only announced.
git archive "$(git write-tree)" | tar x -C "$copy"
cd "$copy"
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE
# Otherwise arbitre looks for the root of the repository above this folder.
git init --quiet --template=
export MISE_TRUSTED_CONFIG_PATHS=$copy
"$@"
