#!/usr/bin/env bash
# Tests release-program.sh without the network. gh is faked, and "GitHub" is a folder: a
# bare repository, and a JSON file for each release.
#
#   scripts/release-program_test.sh             all tests
#   scripts/release-program_test.sh test_...    only these
#
# The test that builds the program needs BUILT_FILES, a folder with the built files, and
# is skipped without it. TARGETS are its platforms, by default all. That of this system has
# to be one of them.
# shellcheck disable=SC2329 # The tests are found by their names.
set -euo pipefail
shopt -s inherit_errexit
root=$(cd "$(dirname "$0")/.." && pwd)

# --- The fake ---

if [[ ${0##*/} == gh ]]; then
  # find_release <condition>: prints the file of the release.
  find_release() {
    local file
    for file in "$HUB"/releases/*; do
      if jq --exit-status "$1" "$file" >/dev/null; then echo "$file"; fi
    done
  }
  change() {
    jq "${@:2}" "$1" >"$HUB/new"
    mv "$HUB/new" "$1"
  }
  case $1 in
    release)
      # gh release upload <tag> --clobber -- <file>...
      [[ $2 == upload && $4 == --clobber && $5 == -- ]]
      release=$(find_release ".tag_name == \"$3\"")
      shift 5
      for file in "$@"; do
        if [[ -f $HUB/fail_at && $file == *$(<"$HUB/fail_at")* ]]; then
          # What GitHub keeps of an upload that broke off.
          # shellcheck disable=SC2016 # These are variables of jq.
          change "$release" --arg name "$file" '.assets += [{name: $name, digest: null, state: "starter", size: 0}]'
          echo "HTTP 502" >&2
          exit 1
        fi
        echo "upload $file" >>"$HUB/log"
        # damage is a filter that changes what GitHub stores.
        change "$release" --arg name "$file" --arg digest "sha256:$(sha256sum <"$file" | cut -c 1-64)" \
          --argjson size "$(wc -c <"$file")" \
          ".assets |= map(select(.name != \$name)) + [{name: \$name, digest: \$digest, state: \"uploaded\", size: \$size} | $(cat "$HUB/damage" 2>/dev/null || echo .)]"
      done
      if [[ -f $HUB/after_upload ]]; then bash "$HUB/after_upload"; fi
      exit
      ;;
    api) shift ;;
    *) exit 1 ;;
  esac
  # gh api [--method PATCH] [--paginate] <path> [-f|-F <name>=<value>]... --jq <filter>
  method=GET fields=()
  while (($#)); do
    case $1 in
      --method) method=$2 && shift ;;
      --jq) filter=$2 && shift ;;
      -f) fields+=(".${2%%=*} = \"${2#*=}\"") && shift ;;
      -F) fields+=(".${2%%=*} = ${2#*=}") && shift ;;
      --paginate) ;;
      *) target=${1#"repos/$GH_REPO/"} ;;
    esac
    shift
  done
  # shellcheck disable=SC2053 # It is a pattern.
  if [[ -f $HUB/fail && "$method $target" == $(<"$HUB/fail") ]]; then
    echo "gh: HTTP 502" >&2
    exit 1
  fi
  case $method:$target in
    GET:git/ref/tags/*)
      if ! commit=$(git --git-dir "$HUB/repository.git" rev-parse --quiet --verify "refs/tags/${target##*/}"); then
        echo '{"message": "Not Found"}'
        echo "gh: Not Found (HTTP 404)" >&2
        exit 1
      fi
      answer="{\"object\": {\"type\": \"commit\", \"sha\": \"$commit\"}}"
      ;;
    GET:releases\?per_page=100) answer=$(jq --slurp . "$HUB"/releases/*) ;;
    GET:releases/*/assets\?per_page=100)
      id=${target#releases/}
      answer=$(jq .assets "$HUB/releases/${id%%/*}")
      ;;
    PATCH:releases/*)
      echo "PATCH ${target#releases/} ${fields[*]}" >>"$HUB/log"
      for field in "${fields[@]}"; do change "$HUB/$target" "$field"; done
      answer=$(<"$HUB/$target")
      ;;
    *)
      echo "the fake gh does not know $method $target" >&2
      exit 1
      ;;
  esac
  jq -r "$filter" <<<"$answer"
  exit
fi

# --- Helpers ---

base=$(mktemp -d)
trap 'rm -rf "$base"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=person GIT_AUTHOR_EMAIL=person@example.com
export GIT_COMMITTER_NAME=person GIT_COMMITTER_EMAIL=person@example.com
if [[ ${BUILT_FILES:-} ]]; then BUILT_FILES=$(cd "$BUILT_FILES" && pwd); fi
mkdir "$base/bin"
ln -s "$root/scripts/release-program_test.sh" "$base/bin/gh"
export PATH=$base/bin:$PATH
readonly manifest=.github/.release-please-manifest.json
readonly failed_upload=mediabox_0.2.0_linux_amd64.tar.gz

failures=0

not_ok() {
  echo "FAILED: $*"
  sed 's/^/    /' "$work/err"
  failures=$((failures + 1))
}

# expect <name> <got> <wanted>
expect() { [[ $2 == "$3" ]] || not_ok "$1 is ${2@Q}, not ${3@Q}"; }
expect_error() { grep -qF -- "$1" "$work/err" || not_ok "the error does not say: $1"; }
must() { "$@" >"$work/out" 2>"$work/err" || not_ok "it failed: $*"; }
must_fail() { if "$@" >"$work/out" 2>"$work/err"; then not_ok "it did not fail: $*"; fi; }

release_program() { "$work/checkout/scripts/release-program.sh" "$@"; }

# release <id> <tag> <draft>
release() {
  jq --null-input --argjson id "$1" --arg tag "$2" --argjson draft "$3" \
    '{id: $id, tag_name: $tag, draft: $draft, html_url: "https://example.com/\($id)", assets: []}' >"$HUB/releases/$1"
}

change_release() { jq "$2" "$HUB/releases/$1" >"$HUB/new" && mv "$HUB/new" "$HUB/releases/$1"; }

# Commits a version to the checkout.
commit_version() {
  echo "{\".\": \"$1\"}" >"$manifest"
  git add .
  git commit --quiet --allow-empty --message "$1"
}

tag_at() { git --git-dir "$HUB/repository.git" update-ref "refs/tags/$1" "$2"; }

# Begins a test in which release-please has just made the tag and the draft of 0.2.0.
begin() {
  mkdir -p "$HUB/releases" "$work/checkout/.github" "$work/checkout/scripts" "$work/release"
  : >"$HUB/log"
  : >"$work/err"
  cp "$root"/scripts/{release-program,platforms}.sh "$work/checkout/scripts"
  git init --quiet --bare --initial-branch main "$HUB/repository.git"
  cd "$work/checkout"
  git init --quiet --initial-branch main
  git remote add origin "$HUB/repository.git"
  commit_version 0.1.0
  commit_version 0.2.0
  commit=$(git rev-parse HEAD)
  echo later >later
  commit_version 0.2.0
  git push --quiet origin main
  tag_at v0.1.0 "$commit^"
  tag_at v0.2.0 "$commit"
  release 1 v0.1.0 false
  release 2 v0.2.0 true
  release 3 built-0123456789abcdef false
  (
    cd "$work/release"
    for name in {linux,darwin}_{amd64,arm64}.tar.gz windows_{amd64,arm64}.zip; do echo "$name" >"mediabox_0.2.0_$name"; done
    sha256sum -- * >"$work/sums"
    mv "$work/sums" SHA256SUMS
  )
}

publish() { release_program publish v0.2.0 "$commit" "$work/release"; }
patches() { grep '^PATCH' "$HUB/log" || true; }
uploads() { grep -c '^upload' "$HUB/log" || true; }

expect_published() {
  expect "what was published" "$(patches)" "PATCH 2 .draft = false .make_latest = \"$1\" .target_commitish = \"main\""
  expect "the files" "$(jq -r '.assets[] | "\(.digest[7:])  \(.name)"' "$HUB/releases/2" | sort -k 2)" \
    "$(cd "$work/release" && sha256sum -- * | sort -k 2)"
}

expect_draft() { expect "what was published" "$(patches)" ""; }

# Nothing at all was changed.
expect_quiet() { expect "what changed on GitHub" "$(<"$HUB/log")" ""; }

# --- commit ---

test_commit_prints_the_commit_that_made_the_version() {
  must release_program commit v0.2.0
  expect commit "$(<"$work/out")" "$commit"
}

test_commit_finds_a_version_that_is_newer_than_the_checkout() {
  git reset --quiet --hard "$commit^"
  git update-ref refs/remotes/origin/main HEAD
  must release_program commit v0.2.0
  expect commit "$(<"$work/out")" "$commit"
}

test_commit_refuses_a_tag_that_is_not_there_or_not_a_version() {
  must_fail release_program commit v0.3.0
  expect_error "The tag v0.3.0 cannot be read"
  for tag in 0.2.0 v0.2 v0.2.0-rc.1 v00.2.0 main --upload-pack=x "v0.2.0 x"; do
    must_fail release_program commit "$tag"
    expect_error "has to be like v1.2.3"
  done
}

test_commit_refuses_a_tag_that_is_not_on_main() {
  git checkout --quiet --detach "$commit^"
  echo unseen >unseen
  commit_version 0.2.0
  git push --quiet --force origin HEAD:refs/tags/v0.2.0
  must_fail release_program commit v0.2.0
  expect_error "is not on main"
  expect commit "$(<"$work/out")" ""
}

test_commit_refuses_a_commit_that_did_not_set_the_version() {
  tag_at v0.2.0 "$(git rev-parse main)"
  must_fail release_program commit v0.2.0
  expect_error "from 0.2.0 to 0.2.0 and not to 0.2.0"
  # And the one of another version.
  tag_at v0.3.0 "$commit"
  must_fail release_program commit v0.3.0
  expect_error "from 0.1.0 to 0.2.0 and not to 0.3.0"
  # And the first commit, which has none before it.
  tag_at v0.1.0 "$(git rev-parse "$commit^")"
  must_fail release_program commit v0.1.0
  expect_error "has no version"
}

test_commit_refuses_a_tag_with_an_object_of_its_own() {
  git tag --annotate --message text annotated "$commit"
  git push --quiet --force origin refs/tags/annotated:refs/tags/v0.2.0
  must_fail release_program commit v0.2.0
  expect_error "points to a tag and not to a commit"
}

# --- prepare ---

test_prepare_refuses_another_version_or_other_files() {
  must_fail release_program prepare v0.3.0 "$work/new"
  expect_error "The version of this commit is 0.2.0 and not 0.3.0"
  echo untracked >file
  must_fail release_program prepare v0.2.0 "$work/new"
  expect_error "?? file"
  rm file
  # Git ignores it, but go:embed does not.
  mkdir -p cmd/mediabox/files
  echo '*.tmp' >.gitignore
  commit_version 0.2.0
  echo ignored >cmd/mediabox/files/old.tmp
  must_fail release_program prepare v0.2.0 "$work/new"
  expect_error "!! cmd/mediabox/files/old.tmp"
  rm cmd/mediabox/files/old.tmp
  must_fail release_program prepare v0.2.0 "$work/release"
  expect_error "The folder is not empty"
}

# It stops before it needs Go.
test_build_refuses_files_that_would_get_into_the_program() {
  local file
  cp "$root/scripts/build-program.sh" scripts
  mkdir -p cmd/mediabox/files
  echo text >cmd/mediabox/files/README.txt
  for file in old.tmp files folder/README.txt; do
    mkdir -p "cmd/mediabox/files/$(dirname "$file")"
    echo other >"cmd/mediabox/files/$file"
    must_fail scripts/build-program.sh "$work/new" linux_amd64
    expect_error "Move these away"
    expect_error "cmd/mediabox/files/$file"
    rm "cmd/mediabox/files/$file"
  done
}

# Only Go is faked, so this needs no built files. publish refuses a folder that does not
# have the archives of all platforms.
test_the_workflow_prepares_what_publish_needs() {
  local call
  mkdir "$work/bin"
  cat >"$work/bin/go" <<'END'
#!/usr/bin/env bash
case "$*" in
  "env GOHOSTOS") echo linux ;;
  "env GOHOSTARCH") echo amd64 ;;
  build\ *)
    while [[ $1 != -o ]]; do shift; done
    echo '#!/bin/sh' >"$2" # also for cmd/fetch, which then does nothing
    chmod +x "$2"
    ;;
  *) exit 1 ;;
esac
END
  chmod +x "$work/bin/go"
  export PATH=$work/bin:$PATH
  unset BUILT_FILES
  (
    cd "$root"
    cp -R --parents LICENSE NOTICE LICENSES build/sources.txt internal/embedded/SHA256SUMS \
      cmd/mediabox/files/README.txt scripts/{build-program.sh,pack-program.py} "$work/checkout"
  )
  commit_version 0.2.0

  rm -r "$work/release"
  call=$(sed -n 's/^ *- run: \(scripts\/release-program\.sh prepare .*\)/\1/p' "$root/.github/workflows/release-program.yml")
  [[ $call ]] || not_ok "the workflow has no step that only runs prepare"
  TAG=v0.2.0 RUNNER_TEMP=$work must bash -euo pipefail -c "$call"
  must publish
  expect_published true
  # The same without platforms, as docs/build.md says.
  must release_program prepare v0.2.0 "$work/default"
  must diff -r "$work/release" "$work/default"
}

# Of this repository as it is, also if it is not committed.
test_prepare_gives_the_same_bytes_twice_and_a_program_that_works() {
  if [[ ! ${BUILT_FILES:-} ]]; then
    echo "skipped, because BUILT_FILES is not set"
    return
  fi
  local version targets release copy
  read -ra targets <<<"${TARGETS:-all}"
  # The tools can come from mise, which would refuse the mise.toml of the copies.
  export MISE_TRUSTED_CONFIG_PATHS=$work BUILT_FILES
  rm -rf "$work/checkout"
  mkdir "$work/checkout"
  cd "$root"
  git ls-files -z --cached --others --exclude-standard | while IFS= read -rd '' file; do
    if [[ -f $file ]]; then cp --parents "$file" "$work/checkout"; fi
  done
  cd "$work/checkout"
  git init --quiet
  git add --force .
  git commit --quiet --message start
  version=$(jq -r '."."' "$manifest")
  must scripts/release-program.sh prepare "v$version" "$work/one" "${targets[@]}"
  cat "$work/out"
  # In another folder, at another time, and by a user with other settings.
  copy=$work/another/checkout
  git clone --quiet "$work/checkout" "$copy"
  must bash -c 'umask 077 && "$@"' - "$copy/scripts/release-program.sh" prepare "v$version" "$work/two" "${targets[@]}"
  must diff -r "$work/one" "$work/two"
  must scripts/release-program.sh test "v$version" "$work/one"
  tail -n 1 "$work/out"

  mkdir "$work/unpacked"
  tar -xzf "$work/one/mediabox_${version}_$(go env GOHOSTOS)_$(go env GOHOSTARCH).tar.gz" -C "$work/unpacked"
  expect "content" "$(cd "$work/unpacked" && find . -type f ! -path './LICENSES/*' | LC_ALL=C sort | xargs)" \
    "./LICENSE ./NOTICE ./SOURCE.txt ./mediabox"
  must diff -r "$root/LICENSES" "$work/unpacked/LICENSES"
  release=built-$(sha256sum <"$root/internal/embedded/SHA256SUMS" | cut -c 1-16)
  must grep "/releases/tag/$release\$" "$work/unpacked/SOURCE.txt"
  must grep -E '^  ffmpeg-[0-9.]+\.tar' "$work/unpacked/SOURCE.txt"
}

test_test_refuses_a_damaged_archive_or_another_version() {
  local archive
  uname() { if [[ $1 == -s ]]; then echo Linux; else echo x86_64; fi; }
  export -f uname
  unset RUNNER_ARCH
  archive=$work/release/$failed_upload
  must_fail release_program test v0.3.0 "$work/release"
  expect_error "There is no mediabox_0.3.0_linux_amd64.tar.gz"
  mkdir "$work/program"
  printf '#!/bin/sh\necho mediabox 0.1.0\n' >"$work/program/mediabox"
  chmod +x "$work/program/mediabox"
  tar -czf "$archive" -C "$work/program" mediabox
  must_fail release_program test v0.2.0 "$work/release"
  expect_error "The checksum of $failed_upload"
  echo "$(sha256sum <"$archive" | cut -c 1-64)  $failed_upload" >"$work/release/SHA256SUMS"
  must_fail release_program test v0.2.0 "$work/release"
  expect_error "--version says: mediabox 0.1.0"
  # The list itself can have to be a certain one. An empty checksum is not "any".
  local wrong
  for wrong in "" "$(printf '%064d' 0)"; do
    must_fail release_program test v0.2.0 "$work/release" "$wrong"
    expect_error "The checksum of SHA256SUMS is $(sha256sum <"$work/release/SHA256SUMS" | cut -c 1-64) and not \"$wrong\""
  done
  must_fail release_program test v0.2.0 "$work/release" "$(sha256sum <"$work/release/SHA256SUMS" | cut -c 1-64)"
  expect_error "--version says: mediabox 0.1.0"
  # An error in the document counts, whatever the exit code is. So does a document
  # without facts of the file.
  local document
  for document in '{"error": {}}' '{"error": null}'; do
    cat >"$work/program/mediabox" <<END
#!/bin/sh
if [ "\$1" = --version ]; then echo mediabox 0.2.0; else echo '$document'; fi
END
    tar -czf "$archive" -C "$work/program" mediabox
    echo "$(sha256sum <"$archive" | cut -c 1-64)  $failed_upload" >"$work/release/SHA256SUMS"
    must_fail release_program test v0.2.0 "$work/release"
    expect_error ": $document"
  done
}

# --- publish ---

test_publish_uploads_all_files_and_then_publishes() {
  must publish
  expect_published true
  expect "last change" "$(tail -n 1 "$HUB/log")" "$(patches)"
  # Again, with nothing to do.
  : >"$HUB/log"
  must publish
  expect_quiet
}

test_publish_refuses_a_wrong_folder() {
  local change
  for change in "rm $failed_upload" "touch other" "touch .other" "echo x >>$failed_upload" "echo x >>SHA256SUMS" \
    "ln -sf /dev/null $failed_upload" "sed -i 1d SHA256SUMS"; do
    cp -R "$work/release" "$work/right"
    (cd "$work/release" && bash -c "$change")
    must_fail publish
    expect_quiet
    rm -rf "$work/release"
    mv "$work/right" "$work/release"
  done
  must publish
}

test_publish_refuses_a_tag_at_another_commit() {
  tag_at v0.2.0 "$(git rev-parse main)"
  must_fail publish
  expect_error "and not to the commit $commit"
  git --git-dir "$HUB/repository.git" update-ref -d refs/tags/v0.2.0
  must_fail publish
  expect_error "did not say what the tag v0.2.0 points to"
  expect_quiet
}

test_publish_needs_exactly_one_draft() {
  rm "$HUB/releases/2"
  must_fail publish
  expect_error "Run the workflow \"release-please\""
  release 2 v0.2.0 true
  release 4 v0.2.0 true
  must_fail publish
  expect_error "4 https://example.com/4"
  expect_error "Delete all but one"
  expect_quiet
}

test_publish_continues_after_an_upload_that_failed() {
  echo "$failed_upload" >"$HUB/fail_at"
  must_fail publish
  expect_error "HTTP 502"
  expect_draft
  expect "files before the failure" "$(uploads)" 3
  rm "$HUB/fail_at"
  : >"$HUB/log"
  must publish
  expect "files after it" "$(uploads)" 4
  expect_published true
}

test_publish_replaces_a_damaged_file() {
  change_release 2 ".assets = [{name: \"$failed_upload\", digest: \"sha256:0\", state: \"uploaded\", size: 1}]"
  must publish
  expect_published true
}

# Another run signs the programs for macOS again, which gives other bytes.
test_publish_replaces_the_files_of_an_earlier_signing() {
  local name
  echo "PATCH *" >"$HUB/fail"
  must_fail publish
  expect_error "HTTP 502"
  expect_draft
  rm "$HUB/fail"
  : >"$HUB/log"
  (
    cd "$work/release"
    for name in mediabox_0.2.0_darwin_{amd64,arm64}.tar.gz; do echo "signed again" >>"$name"; done
    sha256sum -- mediabox_* >SHA256SUMS
  )
  must publish
  expect "the files that were uploaded" "$(grep '^upload' "$HUB/log" | cut -d ' ' -f 2 | LC_ALL=C sort | xargs)" \
    "SHA256SUMS mediabox_0.2.0_darwin_amd64.tar.gz mediabox_0.2.0_darwin_arm64.tar.gz"
  expect_published true
}

test_publish_refuses_a_draft_with_other_files() {
  change_release 2 '.assets = [{name: "other", digest: "sha256:0", state: "uploaded", size: 1}]'
  must_fail publish
  expect_error "Delete them by hand: other"
  expect_quiet
}

# Whatever GitHub stored, only a draft with the right files is published.
test_publish_reads_every_file_back() {
  local damage
  for damage in '.digest = "sha256:0"' '.digest = null' '.size += 1' '.state = "starter"' '.name = "other"' empty; do
    release 2 v0.2.0 true
    echo "if .name == \"$failed_upload\" then $damage else . end" >"$HUB/damage"
    must_fail publish
    expect_error "Nothing was published"
    expect_draft
  done
}

# Somebody else adds a file at the same time.
test_publish_refuses_a_file_that_came_during_the_upload() {
  cat >"$HUB/after_upload" <<END
jq '.assets += [{name: "other", digest: "sha256:0", state: "uploaded", size: 1}]' $HUB/releases/2 >$HUB/new
mv $HUB/new $HUB/releases/2
END
  must_fail publish
  expect_error "Nothing was published"
  expect_draft
}

test_publish_refuses_a_tag_that_moved_during_the_upload() {
  echo "git --git-dir $HUB/repository.git update-ref refs/tags/v0.2.0 $(git rev-parse main)" >"$HUB/after_upload"
  must_fail publish
  expect_error "and not to the commit $commit"
  expect_draft
}

test_publish_never_changes_a_published_release() {
  must publish
  : >"$HUB/log"
  cp "$HUB/releases/2" "$work/published"
  for change in '.assets[0].digest = "sha256:0"' '.assets |= .[1:]' '.assets += [{name: "other"}]'; do
    jq "$change" "$work/published" >"$HUB/releases/2"
    must_fail publish
    expect_error "a release is never changed"
    expect_quiet
  done
}

test_publish_only_makes_the_highest_version_the_latest() {
  release 4 v0.10.0 false
  must publish
  expect_published false
}

# Neither a draft nor a release that is not a version counts.
test_publish_ignores_a_higher_version_that_is_not_published() {
  release 4 v0.10.0 true
  release 5 v9 false
  must publish
  expect_published true
}

test_publish_stops_if_github_fails() {
  local call
  for call in "GET git/*" "GET releases[?]*" "GET releases/2/*" "PATCH *"; do
    echo "$call" >"$HUB/fail"
    must_fail publish
    expect_error "HTTP 502"
    expect_draft
  done
  rm "$HUB/fail"
  must publish
  expect_published true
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
cores=$(nproc)
pids=()
for name in "${tests[@]}"; do
  while (($(jobs -pr | wc -l) >= (cores < 4 ? cores : 4))); do wait -n || true; done
  run_test "$name" >"$base/$name.log" 2>&1 &
  pids+=("$!")
done
failed=0
for i in "${!tests[@]}"; do
  if wait "${pids[i]}"; then
    echo "ok: ${tests[i]}"
  else
    echo "FAILED: ${tests[i]}"
    failed=1
  fi
  # Also says what was skipped or built.
  sed 's/^/    /' "$base/${tests[i]}.log"
done
exit "$failed"
