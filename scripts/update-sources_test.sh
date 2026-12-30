#!/usr/bin/env bash
# Tests update-sources.sh in a small copy of this repository, without the network. curl and
# gh are faked, and "GitHub" is a folder: a bare repository, and a JSON file for each thing.
#
#   scripts/update-sources_test.sh             all tests
#   scripts/update-sources_test.sh test_...    only these
# shellcheck disable=SC2329 # The tests are found by their names.
set -euo pipefail
shopt -s inherit_errexit
root=$(cd "$(dirname "$0")/.." && pwd)

# --- The fakes ---

case ${0##*/} in
  curl)
    output=/dev/stdout
    while (($#)); do
      case $1 in
        --output) output=$2 && shift ;;
        https://*) url=$1 ;;
      esac
      shift
    done
    file=$WEB/${url#https://}
    if [[ $url == */ ]]; then file+=index.html; fi
    if [[ ! -f $file ]]; then
      echo "curl: 404 $url" >&2
      exit 22
    fi
    if [[ $output == /dev/stdout ]]; then cat "$file"; else cp --preserve=timestamps "$file" "$output"; fi
    exit
    ;;
  gh)
    # gh api [--method <method>] <path> [-f <name>=<value>]... [--input -] [--jq <filter>]
    [[ $1 == api ]] && shift
    method=GET filter=. body='{}'
    while (($#)); do
      case $1 in
        --method) method=$2 && shift ;;
        --jq) filter=$2 && shift ;;
        --input) body=$(cat) && shift ;;
        -f)
          name=${2%%=*}
          body=$(jq --arg name "${name%"[]"}" --arg value "${2#*=}" --argjson list "$([[ $name == *"[]" ]] && echo true || echo false)" \
            '.[$name] = if $list then [$value] else $value end' <<<"$body")
          shift
          ;;
        --silent) filter=empty ;;
        --paginate) ;;
        *) target=$1 ;;
      esac
      shift
    done
    target=${target#repos/}
    if [[ $method != GET ]]; then echo "$method $target" >>"$HUB/log"; fi
    # shellcheck disable=SC2053 # It is a pattern.
    if [[ -f $HUB/fail && "$method $target" == $(<"$HUB/fail") ]]; then
      echo "gh: HTTP 502" >&2
      exit 1
    fi
    export GIT_DIR=$HUB/repository.git
    count() { find "$HUB/$1" -type f | wc -l; }
    save() { jq "$2" <<<"$body" >"$HUB/$1"; }
    case $method:$target in
      GET:madler/zlib/releases*) answer=$(<"$HUB/zlib.json") ;;
      GET:*/pulls\?state=open*) answer=$(jq --slurp 'map(select(.state == "open"))' "$HUB"/pulls/*) ;;
      GET:*/pulls\?state=closed*) answer=$(jq --slurp 'map(select(.state == "closed")) | sort_by(-.number)[:1]' "$HUB"/pulls/*) ;;
      GET:*/issues\?*) answer=$(jq --slurp . "$HUB"/issues/*) ;;
      GET:*/issues/*) answer=$(<"$HUB/pulls/${target##*/}") ;;
      POST:*/git/trees)
        export GIT_INDEX_FILE=$HUB/index
        git read-tree "$(jq -r .base_tree <<<"$body")"
        while read -r entry; do
          blob=$(jq -j .content <<<"$entry" | git hash-object -w --stdin)
          git update-index --add --cacheinfo "$(jq -r .mode <<<"$entry"),$blob,$(jq -r .path <<<"$entry")"
        done < <(jq -c '.tree[]' <<<"$body")
        answer="{\"sha\": \"$(git write-tree)\"}"
        ;;
      POST:*/git/commits)
        commit=$(jq -r .message <<<"$body" | GIT_AUTHOR_NAME=bot GIT_AUTHOR_EMAIL='1+jimehbot[bot]@users.noreply.github.com' \
          GIT_COMMITTER_NAME=GitHub GIT_COMMITTER_EMAIL=noreply@github.com \
          git commit-tree "$(jq -r .tree <<<"$body")" -p "$(jq -r '.parents[0]' <<<"$body")")
        answer="{\"sha\": \"$commit\", \"verification\": {\"verified\": ${SIGNED:-true}}}"
        ;;
      POST:*/pulls)
        n=$(($(count pulls)))
        save "pulls/$n" ". + {number: $n, state: \"open\", merged_at: null, user: {login: \"jimehbot[bot]\"}}"
        answer={}
        ;;
      POST:*/comments) answer={} ;;
      PATCH:*/pulls/*)
        n=${target##*/}
        jq --argjson change "$body" '. + $change + if $change.state == "closed" then {closed_by: {login: "jimehbot[bot]"}} else {} end' \
          "$HUB/pulls/$n" >"$HUB/new"
        mv "$HUB/new" "$HUB/pulls/$n"
        answer={}
        ;;
      POST:*/issues) save "issues/$(count issues)" . && answer={} ;;
      *)
        echo "the fake gh does not know $method $target" >&2
        exit 1
        ;;
    esac
    jq -r "$filter" <<<"$answer"
    exit
    ;;
esac

# --- Helpers ---

# A path below $root/.build would be too long for the socket of gpg-agent.
base=$(mktemp -d)
export GNUPGHOME=$base/gnupg
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=person GIT_AUTHOR_EMAIL=person@example.com
export GIT_COMMITTER_NAME=person GIT_COMMITTER_EMAIL=person@example.com
trap 'gpgconf --kill gpg-agent; rm -rf "$base"' EXIT
mkdir -m 700 "$GNUPGHOME"
mkdir "$base/bin" "$base/keys"
ln -s "$root/scripts/update-sources_test.sh" "$base/bin/curl"
ln -s "$root/scripts/update-sources_test.sh" "$base/bin/gh"
export PATH=$base/bin:$PATH
for name in ffmpeg zlib other; do
  gpg --batch --quiet --passphrase '' --quick-generate-key "$name" ed25519 sign never 2>/dev/null
  gpg --armor --export "$name" >"$base/keys/$name.asc"
done

readonly old_sum=1111111111111111111111111111111111111111111111111111111111111111
failures=0

not_ok() {
  echo "FAILED: $*" >&2
  sed 's/^/    /' "$work/err" >&2
  failures=$((failures + 1))
}

# release <project> <version> <days since then> [name of the key] [version in the archive]
release() {
  local project=$1 version=$2 folder file inside=${5:-$2}
  case $project in
    ffmpeg)
      folder=$WEB/ffmpeg.org/releases
      mkdir -p "$work/tar/ffmpeg-$version" "$folder"
      echo "$inside" >"$work/tar/ffmpeg-$version/VERSION"
      echo "<a href=\"ffmpeg-$version.tar.xz\">ffmpeg-$version.tar.xz</a>" >>"$folder/index.html"
      ;;
    zlib)
      folder=$WEB/github.com/madler/zlib/releases/download/v$version
      mkdir -p "$work/tar/zlib-$version" "$folder"
      echo "#define ZLIB_VERSION \"$inside\"" >"$work/tar/zlib-$version/zlib.h"
      jq --arg tag "v$version" --arg at "$(date -u -d "$3 days ago" +%FT%TZ)" \
        '. + [{tag_name: $tag, published_at: $at, draft: false, prerelease: false}]' "$HUB/zlib.json" >"$HUB/new"
      mv "$HUB/new" "$HUB/zlib.json"
      ;;
  esac
  file=$folder/$project-$version.tar.xz
  tar -cJf "$file" -C "$work/tar" "$project-$version"
  gpg --batch --quiet --yes --armor --local-user "${4:-$project}" --detach-sign "$file"
  touch -d "$3 days ago" "$file"
}

# Begins a test with FFmpeg 9.1 and zlib 1.4, both pinned and released.
begin() {
  mkdir -p "$WEB" "$HUB/pulls" "$HUB/issues" "$work/seed/scripts/keys"
  echo '{"state": ""}' | tee "$HUB/pulls/0" >"$HUB/issues/0"
  echo '[]' >"$HUB/zlib.json"
  : >"$HUB/log"
  : >"$work/err"
  release ffmpeg 9.1 40
  release zlib 1.4 50
  git init --quiet --bare --initial-branch main "$HUB/repository.git"
  git -C "$HUB/repository.git" config uploadpack.allowAnySHA1InWant true
  (
    cd "$root"
    cp --parents build/sources.txt NOTICE mediabox.go testmedia/ffprobe.Dockerfile \
      internal/embedded/SHA256SUMS scripts/update-sources.sh "$work/seed"
    cd "$work/seed"
    cp "$base"/keys/{ffmpeg,zlib}.asc scripts/keys
    scripts/update-sources.sh pin 9.1 "$old_sum" 1.4 "$old_sum"
    git init --quiet --initial-branch main
    git add .
    git commit --quiet --message start
    git remote add origin "$HUB/repository.git"
    git push --quiet origin main
  )
}

# Commits a changed file to a branch, as a person does.
person() {
  local branch=$1 file=$2 text=$3
  rm -rf "$work/person"
  git clone --quiet --branch "$branch" "$HUB/repository.git" "$work/person"
  (
    cd "$work/person"
    echo "$text" >>"$file"
    git add .
    git commit --quiet --message "work of a person"
    git push --quiet origin "$branch"
  )
}

# The steps of the workflow, each in a new checkout of main.
checkout() {
  cd "$work"
  rm -rf "$work/checkout"
  git clone --quiet "$HUB/repository.git" "$work/checkout"
  cd "$work/checkout"
}

# Sets action, ffmpeg and zlib.
find_updates() {
  local out
  checkout
  out=$(scripts/update-sources.sh find 2>"$work/err") || return 1
  action=$(sed -n 's/^action=//p' <<<"$out")
  ffmpeg=$(sed -n 's/^ffmpeg=//p' <<<"$out")
  zlib=$(sed -n 's/^zlib=//p' <<<"$out")
}

propose() {
  local sums=
  checkout
  if [[ $action == build ]]; then
    # Other checksums for each version.
    sums=$(sed -E "s/^.{64}/$(sha256sum <<<"$ffmpeg $zlib" | cut -c 1-64)/" internal/embedded/SHA256SUMS)
  fi
  BOT=${BOT-'jimehbot[bot]'} FFMPEG=$ffmpeg ZLIB=$zlib SUMS=${SUMS-$sums} scripts/update-sources.sh propose 2>"$work/err"
}

run() {
  : >"$HUB/log"
  find_updates || return 1
  if [[ $action != none ]]; then propose; fi
}

# expect <name> <got> <wanted>
expect() { [[ $2 == "$3" ]] || not_ok "$1 is ${2@Q}, not ${3@Q}"; }
expect_error() { grep -qF -- "$1" "$work/err" || not_ok "the error does not say: $1"; }
must() { "$@" || not_ok "it failed: $*"; }
must_fail() { if "$@"; then not_ok "it did not fail: $*"; fi; }
quiet() { expect "what changed on GitHub" "$(<"$HUB/log")" ""; }
head_of() { git -C "$HUB/repository.git" rev-parse --quiet --verify "refs/heads/$1" || true; }
pull() { jq -r "$2" "$HUB/pulls/$1"; }
pinned() { git -C "$HUB/repository.git" show update-sources:build/sources.txt | awk '$1 == "ffmpeg" || $1 == "zlib" { print $2 }' | xargs; }

# --- The tests ---

# Nothing is new.
test_nothing_is_new() {
  release ffmpeg 9.0.9 5
  must run
  expect action "$action" none
  quiet
}

# One pull request for both, which the next run leaves alone.
test_one_pull_request_for_both_which_the_next_run_leaves_alone() {
  release ffmpeg 9.1.1 9
  release ffmpeg 9.1.10 4
  release zlib 1.5 4
  must run
  expect versions "$(pinned)" "9.1.10 1.5"
  expect title "$(pull 1 .title)" "fix: update FFmpeg to 9.1.10 and zlib to 1.5"
  expect "changed files" "$(git -C "$HUB/repository.git" diff --name-only main update-sources | xargs)" \
    "NOTICE build/sources.txt internal/embedded/SHA256SUMS mediabox.go testmedia/ffprobe.Dockerfile"
  expect "old versions" "$(git -C "$HUB/repository.git" grep -cE 'ffmpeg-9\.1\.tar|FFmpeg 9\.1,|"9\.1"|zlib 1\.4|1{64}' update-sources -- ':!scripts' || true)" ""
  must run
  expect action "$action" none
  quiet
}

# A young release waits, except in an urgent run, whose result stays.
test_a_young_release_waits_except_in_an_urgent_run_whose_result_stays() {
  release ffmpeg 9.1.1 2
  must run
  expect action "$action" none
  NOW=true must run
  expect versions "$(pinned)" "9.1.1 1.4"
  must run
  expect action "$action" none
  expect state "$(pull 1 .state)" open
}

# Zlib waits since its release on GitHub, and not since the date of its file.
test_zlib_waits_since_its_release_on_github_and_not_since_the_date_of_its_file() {
  release zlib 1.4.1 1
  touch -d "9 days ago" "$WEB"/github.com/madler/zlib/releases/download/v1.4.1/*
  must run
  expect action "$action" none
}

# A newer release replaces the open pull request, once it is ready.
test_a_newer_release_replaces_the_open_pull_request_once_it_is_ready() {
  release ffmpeg 9.1.1 4
  must run
  release ffmpeg 9.1.2 1
  must run
  expect versions "$(pinned)" "9.1.1 1.4"
  touch -d "4 days ago" "$WEB/ffmpeg.org/releases/ffmpeg-9.1.2.tar.xz"
  must run
  expect versions "$(pinned)" "9.1.2 1.4"
  expect title "$(pull 1 .title)" "fix: update FFmpeg to 9.1.2"
  expect commits "$(git -C "$HUB/repository.git" rev-list --count main..update-sources)" 1
  expect "number of pull requests" "$(find "$HUB/pulls" -type f | wc -l)" 2
}

# An interrupted run is continued.
test_an_interrupted_run_is_continued() {
  release ffmpeg 9.1.1 4
  must find_updates
  must propose
  rm "$HUB/pulls/1"
  must run
  expect action "$action" open
  expect state "$(pull 1 .state)" open
}

# A failure on GitHub is an error.
test_a_failure_on_github_is_an_error() {
  release ffmpeg 9.1.1 4
  for call in "GET *state=open*" "GET *state=closed*" "GET */issues/1"; do
    jq '.state = "closed" | .number = 1' "$HUB/pulls/0" >"$HUB/pulls/1"
    echo "$call" >"$HUB/fail"
    must_fail find_updates
    expect_error "HTTP 502"
  done
  rm "$HUB/pulls/1"
  echo "POST *" >"$HUB/fail"
  must_fail run
  expect branch "$(head_of update-sources)" ""
}

# An archive that cannot be downloaded is an error, and does not count as "nothing is new".
test_an_archive_that_is_missing() {
  release ffmpeg 9.1.1 4
  rm "$WEB/ffmpeg.org/releases/ffmpeg-9.1.1.tar.xz"
  must_fail run
  expect_error "curl: 404"
  expect "what find found" "${ffmpeg:-nothing}" nothing
}

# The work of a person stays.
test_the_work_of_a_person_stays() {
  release ffmpeg 9.1.1 4
  must run
  person update-sources mediabox.go "// facts"
  before=$(head_of update-sources)
  must run
  expect action "$action" none
  release ffmpeg 9.1.2 4
  must_fail run
  expect_error "A person changed update-sources"
  expect branch "$(head_of update-sources)" "$before"
}

# A pull request that a person opened, or lets GitHub merge, is not changed.
test_a_person_takes_care_of_the_pull_request() {
  local change
  release ffmpeg 9.1.1 4
  must run
  cp "$HUB/pulls/1" "$work/pull"
  for change in '.user.login = "jimeh"' '.auto_merge = {}'; do
    jq "$change" "$work/pull" >"$HUB/pulls/1"
    must run
    quiet
  done
  release ffmpeg 9.1.2 4
  for change in '.user.login = "jimeh"' '.auto_merge = {}'; do
    jq "$change" "$work/pull" >"$HUB/pulls/1"
    must_fail run
    expect_error "A person changed update-sources"
    quiet
  done
}

# A person pushes while the files are built.
test_a_person_pushes_while_the_files_are_built() {
  release ffmpeg 9.1.1 4
  must run
  release ffmpeg 9.1.2 4
  must find_updates
  person update-sources mediabox.go "// facts"
  before=$(head_of update-sources)
  must_fail propose
  expect branch "$(head_of update-sources)" "$before"
}

# Git refuses to replace a commit that came at the last moment.
test_git_refuses_to_replace_a_commit_that_came_at_the_last_moment() {
  release ffmpeg 9.1.1 4
  must run
  release ffmpeg 9.1.2 4
  must find_updates
  # Between the look at the branch and the push.
  mkdir "$work/late"
  cat >"$work/late/jq" <<END
#!/usr/bin/env bash
if [[ ! -e $work/late/done && \$* == *rawfile* ]]; then
  touch $work/late/done
  git --git-dir $HUB/repository.git update-ref refs/heads/update-sources \
    \$(git --git-dir $HUB/repository.git commit-tree -p update-sources -m late "update-sources^{tree}")
fi
exec $(type -P jq) "\$@"
END
  chmod +x "$work/late/jq"
  PATH=$work/late:$PATH must_fail propose
  expect "last commit" "$(git -C "$HUB/repository.git" log -1 --format=%s update-sources)" late
}

# A refused pull request only comes back for other versions or by hand.
test_a_refused_pull_request_only_comes_back_for_other_versions_or_by_hand() {
  release ffmpeg 9.1.1 4
  must run
  git -C "$HUB/repository.git" update-ref refs/pull/1/head update-sources
  git -C "$HUB/repository.git" update-ref -d refs/heads/update-sources
  jq '.state = "closed" | .closed_by.login = "jimeh"' "$HUB/pulls/1" >"$HUB/new" && mv "$HUB/new" "$HUB/pulls/1"
  must run
  expect action "$action" none
  AGAIN=true must find_updates
  expect action "$action" build
  release zlib 1.4.1 4
  must run
  expect title "$(pull 2 .title)" "fix: update FFmpeg to 9.1.1 and zlib to 1.4.1"
}

# A pull request without a use is closed.
test_a_pull_request_without_a_use_is_closed() {
  release ffmpeg 9.1.1 4
  must run
  sed -i /9.1.1/d "$WEB/ffmpeg.org/releases/index.html"
  must run
  expect state "$(pull 1 .state)" closed
  expect branch "$(head_of update-sources)" ""
  # It was not a person who closed it, so the version can come back.
  release ffmpeg 9.1.1 4
  must run
  expect state "$(pull 2 .state)" open
}

# The same, but it has the work of a person.
test_a_pull_request_of_a_person_without_a_use_stays() {
  release ffmpeg 9.1.1 4
  must run
  person update-sources mediabox.go "// facts"
  before=$(head_of update-sources)
  sed -i /9.1.1/d "$WEB/ffmpeg.org/releases/index.html"
  must run
  expect state "$(pull 1 .state)" open
  expect branch "$(head_of update-sources)" "$before"
}

# A conflict with main is built again, and a change elsewhere is not.
test_a_conflict_with_main_is_built_again_and_a_change_elsewhere_is_not() {
  release ffmpeg 9.1.1 4
  must run
  person main README.md "text"
  must run
  expect action "$action" none
  rm -rf "$work/person"
  git clone --quiet "$HUB/repository.git" "$work/person"
  (
    cd "$work/person"
    sed -i 's/^......../00000000/' internal/embedded/SHA256SUMS
    git commit --quiet --all --message "other checksums"
    git push --quiet origin main
  )
  must run
  expect action "$action" build
  expect parent "$(git -C "$HUB/repository.git" rev-parse update-sources^)" "$(head_of main)"
}

# Main changes while the files are built.
test_main_changes_while_the_files_are_built() {
  release ffmpeg 9.1.1 4
  must find_updates
  checkout
  person main build/Makefile "# other"
  if BOT='jimehbot[bot]' FFMPEG=$ffmpeg ZLIB=$zlib SUMS=$(<internal/embedded/SHA256SUMS) scripts/update-sources.sh propose 2>"$work/err"; then
    not_ok "it did not fail"
  fi
  expect_error "has changed on main"
  quiet
}

# An old run is started again after the merge.
test_an_old_run_is_started_again_after_the_merge() {
  release ffmpeg 9.1.1 4
  release ffmpeg 9.1.2 4
  must run
  git -C "$HUB/repository.git" update-ref refs/heads/main update-sources
  git -C "$HUB/repository.git" update-ref -d refs/heads/update-sources
  rm "$HUB/pulls/1"
  ffmpeg="9.1.1 $old_sum" action=build
  must_fail propose
  expect_error "main already has FFmpeg 9.1.2"
}

# An archive with the signature of another key.
test_an_archive_with_the_signature_of_another_key() {
  release ffmpeg 9.1.1 4 other
  must_fail run
  expect_error "FFmpeg 9.1.1 has no signature by the key"
}

# An old archive with a new name.
test_an_old_archive_with_a_new_name() {
  release ffmpeg 9.1.1 4 ffmpeg 9.0.9
  must_fail run
  expect_error "The archive of FFmpeg 9.1.1 has the version '9.0.9'"
}

# An archive that was changed after it was signed.
test_an_archive_that_was_changed_after_it_was_signed() {
  release zlib 1.4.1 4
  echo more >>"$WEB/github.com/madler/zlib/releases/download/v1.4.1/zlib-1.4.1.tar.xz"
  touch -d "4 days ago" "$WEB/github.com/madler/zlib/releases/download/v1.4.1/zlib-1.4.1.tar.xz"
  must_fail run
  expect_error "zlib 1.4.1 has no signature by the key"
}

# An archive without a signature.
test_an_archive_without_a_signature() {
  release ffmpeg 9.1.1 4
  rm "$WEB/ffmpeg.org/releases/ffmpeg-9.1.1.tar.xz.asc"
  must_fail run
  expect_error "FFmpeg 9.1.1 has no signature by the key"
}

# Names that are not versions.
test_names_that_are_not_versions() {
  release ffmpeg 9.1.1 4
  # shellcheck disable=SC2016 # Nothing may expand it.
  echo '<a href="ffmpeg-9.1.2$(id).tar.xz">x</a> <a href="ffmpeg-9.1.3-rc1.tar.xz">x</a>' >>"$WEB/ffmpeg.org/releases/index.html"
  jq '. + [{tag_name: "v1.4.1.2", published_at: "2020-01-01T00:00:00Z"}, {tag_name: "v1.4.9", published_at: "2020-01-01T00:00:00Z", prerelease: true}]' \
    "$HUB/zlib.json" >"$HUB/new" && mv "$HUB/new" "$HUB/zlib.json"
  must run
  expect versions "$(pinned)" "9.1.1 1.4"
}

# Wrong input of the job with the key.
test_wrong_input_of_the_job_with_the_key() {
  release ffmpeg 9.1.1 4
  must find_updates
  good=$ffmpeg
  for ffmpeg in "9.1.1; id $old_sum" "9.1.1 $old_sum"$'\n'"x" "9.1.1" "../9.1.1 $old_sum"; do
    must_fail propose
    expect_error "This is not a version"
  done
  ffmpeg=$good
  SUMS="$old_sum  /etc/passwd" must_fail propose
  expect_error "There are no new checksums"
  SUMS='' must_fail propose
  BOT='other[bot]' must_fail propose
  expect_error "The app is"
  quiet
}

# A commit that GitHub did not sign.
test_a_commit_that_github_did_not_sign() {
  release ffmpeg 9.1.1 4
  SIGNED=false must_fail run
  expect branch "$(head_of update-sources)" ""
}

# One issue for each other version.
test_one_issue_for_each_other_version() {
  release ffmpeg 9.1.1 4
  release ffmpeg 9.2 0
  release ffmpeg 9.2.1 0
  release ffmpeg 10.0 0
  release zlib 1.5 0
  release zlib 2.0 0
  checkout
  must scripts/update-sources.sh announce 2>"$work/err"
  expect titles "$(jq -r .title "$HUB"/issues/[1-9]*)" $'FFmpeg 9.2 is available\nFFmpeg 10.0 is available\nzlib 2 is available'
  # Somebody changes the title of one, and the text of another one.
  jq '.title = "look at this"' "$HUB/issues/1" >"$HUB/new" && mv "$HUB/new" "$HUB/issues/1"
  jq '.body = null' "$HUB/issues/2" >"$HUB/new" && mv "$HUB/new" "$HUB/issues/2"
  : >"$HUB/log"
  must scripts/update-sources.sh announce 2>"$work/err"
  quiet
}

# --- Run them ---

# run_test <function>: in its own folder, with its output in a file.
run_test() {
  work=$base/$1
  export WEB=$work/web HUB=$work/hub
  mkdir -p "$work"
  begin
  "$1"
  cd "$root"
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
    sed 's/^/    /' "$base/${tests[i]}.log"
    failed=1
  fi
done
exit "$failed"
