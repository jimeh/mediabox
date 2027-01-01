#!/usr/bin/env bash
# Tests how release-files.sh finds the version that waits for its built files, without the
# network. gh and curl are faked, and "GitHub" is a folder: a JSON file with the pull
# requests, and the SHA256SUMS of each release.
#
#   scripts/release-files_test.sh             all tests
#   scripts/release-files_test.sh test_...    only these
# shellcheck disable=SC2329 # The tests are found by their names.
set -euo pipefail
shopt -s inherit_errexit
root=$(cd "$(dirname "$0")/.." && pwd)

# --- The fakes ---

case ${0##*/} in
  curl)
    url=${!#}
    file=$HUB/releases/${url#"https://github.com/$GH_REPO/releases/download/"}
    if [[ -f $file ]]; then exec cat "$file"; fi
    echo "curl: 404 $url" >&2
    exit 22
    ;;
  gh)
    # gh pr list --base <branch> --state merged --limit <n> --json <fields> --jq <filter>
    [[ "$1 $2" == "pr list" ]] && shift 2
    while (($#)); do
      case $1 in
        --base) base=$2 ;;
        --state) [[ $2 == merged ]] ;;
        --jq) filter=$2 ;;
        --limit | --json) ;;
        *) exit 1 ;;
      esac
      shift 2
    done
    if [[ -f $HUB/fail ]]; then
      echo "gh: HTTP 502" >&2
      exit 1
    fi
    jq --arg base "$base" 'map(select(.base == $base))' "$HUB/pulls" | jq --raw-output "$filter"
    exit
    ;;
esac

# --- Helpers ---

base=$(mktemp -d)
trap 'rm -rf "$base"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=person GIT_AUTHOR_EMAIL=person@example.com
export GIT_COMMITTER_NAME=person GIT_COMMITTER_EMAIL=person@example.com
mkdir "$base/bin"
ln -s "$root/scripts/release-files_test.sh" "$base/bin/gh"
ln -s "$root/scripts/release-files_test.sh" "$base/bin/curl"
export PATH=$base/bin:$PATH
readonly sums=internal/embedded/SHA256SUMS

failures=0

not_ok() {
  echo "FAILED: $*"
  sed 's/^/    /' "$work/err"
  failures=$((failures + 1))
}

release_files() { "$work/checkout/scripts/release-files.sh" "$@" >"$work/out" 2>"$work/err"; }

# expect_output <mode> <output>
expect_output() {
  if ! release_files "$1"; then
    not_ok "$1 failed"
  elif [[ $(<"$work/out") != "$2" ]]; then
    not_ok "$1 printed $(<"$work/out"), not ${2:-nothing}"
  fi
}

# expect_failure <mode> <error>
expect_failure() {
  if release_files "$1"; then
    not_ok "$1 did not fail"
  elif [[ -s $work/out ]]; then
    not_ok "$1 printed $(<"$work/out")"
  elif ! grep -qF -- "$2" "$work/err"; then
    not_ok "the error of $1 does not say: $2"
  fi
}

# Commits built files, whose SHA256SUMS has this text.
commit_files() {
  echo "$1" >"$sums"
  git add .
  git commit --quiet --allow-empty --message "$1"
}

# merged <commit> <label> [base]: adds a pull request.
merged() {
  jq --arg commit "$1" --arg label "$2" --arg base "${3:-main}" \
    '. + [{base: $base, labels: [{name: "other"}, {name: $label}], mergeCommit: {oid: $commit}}]' "$HUB/pulls" >"$HUB/new"
  mv "$HUB/new" "$HUB/pulls"
}

# release <commit> [text]: releases its built files, or something else with their tag.
release() {
  local folder
  folder=$HUB/releases/built-$(git show "$1:$sums" | sha256sum | cut -c 1-16)
  mkdir "$folder"
  if (($# == 2)); then echo "$2" >"$folder/SHA256SUMS"; else git show "$1:$sums" >"$folder/SHA256SUMS"; fi
}

# Begins a test with three commits, which have three different SHA256SUMS. The middle one is
# checked out.
begin() {
  mkdir -p "$HUB/releases" "$work/checkout/scripts" "$work/checkout/internal/embedded"
  echo '[]' >"$HUB/pulls"
  cp "$root/scripts/release-files.sh" "$work/checkout/scripts"
  cd "$work/checkout"
  git init --quiet --initial-branch main
  commit_files first
  first=$(git rev-parse HEAD)
  commit_files second
  second=$(git rev-parse HEAD)
  commit_files third
  third=$(git rev-parse HEAD)
  git checkout --quiet --detach "$second"
}

# --- Tests ---

# Also if the built files of the current commit are not released, which is normal now.
test_no_version_waits() {
  merged "$first" "autorelease: tagged"
  merged "$second" "autorelease: pending" another-branch
  expect_output missing ""
  expect_output check-released ""
}

test_the_files_of_an_older_version_are_missing() {
  release "$second"
  merged "$first" "autorelease: pending"
  expect_output missing "$first"
  expect_failure check-released "The built files of the commit $first are not released"
}

test_the_files_of_a_newer_version_are_missing() {
  release "$second"
  merged "$third" "autorelease: pending"
  expect_output missing "$third"
  expect_failure check-released "The built files of the commit $third are not released"
}

test_the_files_are_released_already() {
  release "$first"
  merged "$first" "autorelease: pending"
  expect_output missing ""
  expect_output check-released "$first"
}

test_a_release_with_other_files_does_not_count() {
  release "$first" other
  merged "$first" "autorelease: pending"
  expect_output missing "$first"
  expect_failure check-released "are not released"
}

# release-please would make all of them.
test_two_versions_wait() {
  release "$first"
  merged "$first" "autorelease: pending"
  merged "$third" "autorelease: pending"
  expect_failure missing "More than one"
  expect_failure check-released "More than one"
}

# Otherwise it would look as if no version waits.
test_github_does_not_answer() {
  merged "$first" "autorelease: pending"
  touch "$HUB/fail"
  expect_failure missing "HTTP 502"
  expect_failure check-released "HTTP 502"
}

test_the_commit_is_not_in_the_checkout() {
  merged 0123456789012345678901234567890123456789 "autorelease: pending"
  expect_failure missing "0123456789012345678901234567890123456789"
  expect_failure check-released "0123456789012345678901234567890123456789"
}

# --- Run them ---

# run_test <function>: in its own folder.
run_test() {
  work=$base/$1
  export HUB=$work/hub
  mkdir -p "$work"
  begin
  "$1"
  ((failures == 0))
}

tests=("$@")
if ((! $#)); then mapfile -t tests < <(compgen -A function test_); fi
echo "Running ${#tests[@]} tests"
failed=0
for name in "${tests[@]}"; do
  (run_test "$name") >"$base/$name.log" 2>&1 &
  if wait "$!"; then
    echo "ok: $name"
  else
    echo "FAILED: $name"
    sed 's/^/    /' "$base/$name.log"
    failed=1
  fi
done
exit "$failed"
