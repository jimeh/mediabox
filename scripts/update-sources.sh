#!/usr/bin/env bash
# Keeps FFmpeg and zlib up to date, for the workflow "Update sources". docs/build.md
# has the rules.
#
#   scripts/update-sources.sh find       says which versions to pin, and what has to be done
#                                        for that. Changes nothing
#   scripts/update-sources.sh pin <version of FFmpeg> <SHA-256> <version of zlib> <SHA-256>
#                                        writes them into all files that name them
#   scripts/update-sources.sh propose    makes the pull request say what find found. Only for
#                                        the workflow
#   scripts/update-sources.sh announce   opens an issue for each version that is not a mere
#                                        update. Only for the workflow
#
# Settings of find and propose, which are on if they are "true":
#
#   NOW     does not wait until a release is three days old
#   AGAIN   also proposes what a person has refused by closing the pull request
#
# propose also needs the versions and checksums in FFMPEG and ZLIB, the new SHA256SUMS in
# SUMS, and the login of the app in BOT. It never runs or unpacks anything from the network.
# All but pin need gh, and GH_TOKEN has to be a token that may do what they do.
set -euo pipefail
shopt -s inherit_errexit

mode=${1:-}
case $mode:$# in
  find:1 | propose:1 | announce:1 | pin:5) ;;
  *)
    echo "usage: scripts/update-sources.sh find | pin <FFmpeg> <SHA-256> <zlib> <SHA-256> | propose | announce" >&2
    exit 2
    ;;
esac
cd "$(dirname "$0")/.."

readonly repository=jimeh/mediabox
readonly branch=update-sources
# Makes the pull requests. What anybody else did on the branch is never replaced.
readonly bot='jimehbot[bot]'
readonly bot_commit='^[0-9]+\+jimehbot\[bot\]@users\.noreply\.github\.com noreply@github\.com$'
readonly sums=internal/embedded/SHA256SUMS
# What the built files are made from.
readonly inputs=(module host build internal/hostile "$sums")
readonly wait_days=3
readonly number='(0|[1-9][0-9]{0,3})'

say() { echo "$*" >&2; }

fail() {
  say "$@"
  exit 1
}

# --- Versions ---

title_of() {
  case $1 in
    ffmpeg) echo FFmpeg ;;
    zlib) echo zlib ;;
  esac
}

address() {
  case $1 in
    ffmpeg) echo "https://ffmpeg.org/releases/ffmpeg-$2.tar.xz" ;;
    zlib) echo "https://github.com/madler/zlib/releases/download/v$2/zlib-$2.tar.xz" ;;
  esac
}

# Prints the part of a version that a mere update does not change. FFmpeg keeps a branch for
# each X.Y, whose point releases X.Y.Z only fix things. zlib has a single line: 1.4 was the
# release with the security fixes after 1.3.2, and its interface only changes with the first
# number.
line_of() {
  case $1 in
    ffmpeg) cut -d . -f 1-2 <<<"$2" ;;
    zlib) cut -d . -f 1 <<<"$2" ;;
  esac
}

# Says whether the first version is higher than the second one.
newer() { [[ $1 != "$2" && $(printf '%s\n' "$1" "$2" | sort -V | tail -n 1) == "$1" ]]; }

# Checks "<version> <SHA-256>", because it gets into files, addresses and texts.
check_pin() {
  if [[ ! $1 =~ ^$number(\.$number){1,2}\ [0-9a-f]{64}$ ]]; then
    fail "This is not a version and its SHA-256: ${1@Q}"
  fi
}

# Prints the pins of a commit or tree, as a line with name, version and SHA-256 for each
# project, first FFmpeg and then zlib.
pins() {
  git show "$1:build/sources.txt" |
    awk '$1 == "ffmpeg" || $1 == "zlib" { print $1, $2, $4 }' | sort
}

# Prints the version and the SHA-256 of a project from what pins printed.
pin_of() { sed -n "s/^$1 //p" <<<"$2"; }

download() {
  curl --fail --silent --show-error --location --proto =https --proto-redir =https \
    --retry 3 --max-time 600 --max-filesize 100M "$@"
}

# Prints all releases of a project, each with the time since when it is published, or with 0
# if only the date of its archive says that. Test versions are not in it, such as 1.3.1.2 of
# zlib.
releases() {
  local answer
  case $1 in
    ffmpeg)
      answer=$(download https://ffmpeg.org/releases/)
      sed -nE "s/.*href=\"ffmpeg-($number(\.$number){1,2})\.tar\.xz\".*/\1 0/p" <<<"$answer"
      ;;
    zlib)
      answer=$(gh api "repos/madler/zlib/releases?per_page=100" --jq \
        '.[] | select(.draft or .prerelease | not) | "\(.tag_name) \(.published_at | fromdateiso8601)"')
      sed -nE "s/^v($number(\.$number){1,2}) ([0-9]+)$/\1 \5/p" <<<"$answer"
      ;;
  esac
}

# Sets listed to all releases of a project. Stops if the pinned one is not there, because
# then the list cannot be right, or somebody has withdrawn that version.
list_releases() {
  listed=$(releases "$1")
  if ! grep -qE "^${2//./\\.} " <<<"$listed"; then
    fail "$(title_of "$1") $2 is pinned, but not in the list of releases."
  fi
}

# --- Archives ---

# Fails unless the project signed the archive, and it has that version. A signature does not
# cover the name of the file, so the server could give an old version instead.
check_archive() {
  local project=$1 version=$2 archive=$3 found
  gpg --batch --quiet --yes --dearmor --output "$folder/$project.gpg" "scripts/keys/$project.asc"
  if ! download --output "$archive.asc" "$(address "$project" "$version").asc" ||
    ! gpgv --quiet --keyring "$folder/$project.gpg" "$archive.asc" "$archive" >&2; then
    fail "$(title_of "$project") $version has no signature by the key in scripts/keys. A person has to find out why."
  fi
  case $project in
    ffmpeg) found=$(tar -xJOf "$archive" "ffmpeg-$version/VERSION") ;;
    zlib) found=$(tar -xJOf "$archive" "zlib-$version/zlib.h" | sed -n 's/^#define ZLIB_VERSION "\(.*\)"$/\1/p') ;;
  esac
  if [[ $found != "$version" ]]; then
    fail "The archive of $(title_of "$project") $version has the version ${found@Q}."
  fi
}

# Prints the version and the SHA-256 to pin: of the newest release that is ready, or of the
# pinned one. The third argument is what the branch pins. That stays ready, so that a daily
# run does not take back what was proposed without waiting.
choose() {
  local project=$1 pinned=$2 proposed=$3 version published archive sum changed ready listed
  list_releases "$project" "${pinned% *}"
  while read -r version published; do
    if [[ $(line_of "$project" "$version") != "$(line_of "$project" "${pinned% *}")" ]] ||
      ! newer "$version" "${pinned% *}"; then
      continue
    fi
    archive=$folder/$project-$version.tar.xz
    # The time of the file is then that of the server, or now if it does not say one.
    download --remote-time --output "$archive" "$(address "$project" "$version")"
    sum=$(sha256sum <"$archive" | cut -c 1-64)
    changed=$(stat --format %Y "$archive")
    ready=$(((changed > published ? changed : published) + wait_days * 24 * 60 * 60))
    if [[ ${NOW:-} != true && "$version $sum" != "$proposed" ]] && ((ready > $(date +%s))); then
      say "$(title_of "$project") $version waits until $(date --utc --date "@$ready" '+%F %R UTC')."
      continue
    fi
    check_archive "$project" "$version" "$archive"
    say "$(title_of "$project") $version is ready and replaces ${pinned% *}."
    echo "$version $sum"
    return
  done < <(sort -rV <<<"$listed")
  say "$(title_of "$project") stays at ${pinned% *}."
  echo "$pinned"
}

# --- The state on GitHub ---

# Sets main and head to the commits of main and of the branch, which can be empty, and
# pinned to the pins of main.
fetch() {
  local answer
  git fetch --quiet --no-tags origin refs/heads/main
  main=$(git rev-parse FETCH_HEAD)
  pinned=$(pins "$main")
  answer=$(git ls-remote origin "refs/heads/$branch")
  head=${answer%%[[:space:]]*}
  if [[ $head ]]; then git fetch --quiet --no-tags origin "$head"; fi
}

# Says whether the app made all commits that a commit has and main does not. GitHub is the
# committer of what an app creates through the API.
made_by_bot() {
  local commits line
  commits=$(git log --format='%ae %ce' "$main..$1") || fail "Git cannot read the commits of $1."
  while read -r line; do
    if [[ $line && ! $line =~ $bot_commit ]]; then return 1; fi
  done <<<"$commits"
}

# Says whether a person closed the last pull request of the branch, and it had the same
# versions. Its commit says so, because people can change its texts. Bash does not stop at an
# error in a condition, so each one is caught here.
refused() {
  local last closer old
  last=$(gh api "repos/$repository/pulls?state=closed&head=${repository%/*}:$branch&sort=created&direction=desc&per_page=1" \
    --jq '.[] | select(.merged_at == null) | .number') || fail "GitHub did not say which pull requests are closed."
  if [[ ! $last ]]; then return 1; fi
  closer=$(gh api "repos/$repository/issues/$last" --jq '.closed_by.login') || fail "GitHub did not say who closed pull request $last."
  if [[ $closer == "$bot" ]]; then return 1; fi
  git fetch --quiet --no-tags origin "refs/pull/$last/head" || fail "Git cannot get pull request $last."
  old=$(pins FETCH_HEAD) || fail "Pull request $last has no list of sources."
  [[ $old == "$wanted" ]]
}

# Compares the branch and its pull request with the wanted pins, and sets action:
#
#   none    everything is right, or a person takes care of it
#   build   the branch needs a new commit, and so new checksums
#   open    only the pull request or its title is missing
#   close   nothing is left to update
#
# Also sets pull to the number of the pull request, and title to the title it should have.
plan() {
  local answer author auto_merge old_title merged=
  answer=$(gh api "repos/$repository/pulls?state=open&head=${repository%/*}:$branch" \
    --jq '.[] | "\(.number) \(.user.login) \(.auto_merge != null) \(.title)"')
  if [[ $answer == *$'\n'* ]]; then
    fail "The branch $branch has several pull requests. Close all but one."
  fi
  read -r pull author auto_merge old_title <<<"$answer"
  title=$(make_title)

  # Auto-merge stays on after a push, and would merge versions that nobody has looked at.
  local bots=true
  if [[ $pull && ($author != "$bot" || $auto_merge == true) ]] || { [[ $head ]] && ! made_by_bot "$head"; }; then bots=false; fi
  if [[ $head ]]; then
    # Nothing if there is a conflict. A branch that is only behind main can stay as it is.
    if merged=$(git merge-tree --write-tree "$main" "$head"); then
      merged=$(pins "$merged")
    elif [[ $? == 1 ]]; then
      merged=conflict
    else
      fail "Git cannot merge main and $branch."
    fi
  fi

  action=none
  if [[ $wanted == "$pinned" ]]; then
    if [[ ! $pull ]]; then
      say "There is nothing to update."
    elif [[ $bots == false ]]; then
      say "Pull request $pull has nothing to update any more, but a person changed it, so it stays."
    else
      action=close
    fi
  elif [[ ! $pull && ${AGAIN:-} != true ]] && refused; then
    say "A person closed the pull request for these versions. Start the workflow by hand to get a new one."
  elif [[ $bots == false ]]; then
    if [[ ! $pull || $merged != "$wanted" ]]; then
      fail "A person changed $branch or its pull request, and that does not propose these versions, or has" \
        "conflicts with main. Merge it first, or close it and delete the branch:"$'\n'"$wanted"
    fi
    say "Pull request $pull is right, and has the work of a person."
  elif [[ $merged != "$wanted" ]]; then
    action=build
    if ! git diff --quiet HEAD "$main" -- "${inputs[@]}"; then
      fail "What the built files are made from has changed on main. Start a new run instead of an old one."
    fi
  elif [[ ! $pull || $old_title != "$title" ]]; then
    action=open
  else
    say "Pull request $pull is right."
  fi
  say "To do: $action"
}

# --- Texts ---

make_title() {
  local project version parts=()
  for project in ffmpeg zlib; do
    version=$(pin_of "$project" "$wanted")
    if [[ $version != "$(pin_of "$project" "$pinned")" ]]; then
      parts+=("$(title_of "$project") to ${version% *}")
    fi
  done
  # release-please makes a patch version for a fix, and puts this into the changelog.
  if ((${#parts[@]})); then echo "fix: update ${parts[0]}${parts[1]:+ and ${parts[1]}}"; fi
}

# The body becomes the message of the commit on main. release-please reads that too, so no
# line may look like a type of a commit. GitHub keeps line breaks, so each paragraph is one
# line.
make_body() {
  local project old new
  for project in ffmpeg zlib; do
    old=$(pin_of "$project" "$pinned")
    new=$(pin_of "$project" "$wanted")
    if [[ $old == "$new" ]]; then continue; fi
    case $project in
      ffmpeg) echo "- FFmpeg ${new% *} replaces ${old% *}, with [these changes](https://github.com/FFmpeg/FFmpeg/compare/n${old% *}...n${new% *})." ;;
      zlib) echo "- zlib ${new% *} replaces ${old% *}, with [these changes](https://github.com/madler/zlib/compare/v${old% *}...v${new% *})." ;;
    esac
  done
  cat <<'END'

The workflow "Update sources" made this. The archives have valid signatures by the keys in `scripts/keys`, and `SHA256SUMS` is from a build of them, which CI repeats.

A person has to check before the merge:

1. **CI has passed.** It compares the facts of the test files with the recorded ones. If some are different now, check them by hand and record them, as `testmedia/README.md` describes, and raise `factsVersion`.
2. **Whether other files can give other facts**, which CI cannot see. Look for changes in the demuxers, parsers and decoders that `build/configure-ffmpeg.sh` lists, and in the common code of libavformat and libavcodec. If the same file can give other facts than before, raise `factsVersion` in `mediabox.go`.
3. **The licenses in `LICENSES`**, if the changes touch those of FFmpeg or zlib.

Push such commits to this branch. The workflow then leaves it as it is, also when there is a newer version.

After the merge, the pull request of release-please has this update. Merge that one too, which releases the built files and the version.
END
}

# --- Changes ---

# Replaces a regular expression in a file. Fails unless exactly one line has it.
replace() {
  local file=$1 expression=$2 text=$3
  if [[ $(grep -cE "$expression" "$file") != 1 ]]; then
    fail "$file does not have exactly one line like $expression"
  fi
  sed -i -E "s|$expression|$text|" "$file"
}

pin() {
  local ffmpeg=$1 ffmpeg_sum=$2 zlib=$3 zlib_sum=$4 url
  check_pin "$ffmpeg $ffmpeg_sum"
  check_pin "$zlib $zlib_sum"
  url=$(address ffmpeg "$ffmpeg")
  replace build/sources.txt '^ffmpeg .*$' "ffmpeg $ffmpeg $url $ffmpeg_sum"
  replace build/sources.txt '^zlib .*$' "zlib $zlib $(address zlib "$zlib") $zlib_sum"
  replace mediabox.go '^const ffmpeg = ".*"$' "const ffmpeg = \"$ffmpeg\""
  replace NOTICE '^- FFmpeg [0-9.]+,' "- FFmpeg $ffmpeg,"
  replace NOTICE '^- zlib [0-9.]+,' "- zlib $zlib,"
  # The tests compare the facts with those of the same version.
  replace testmedia/ffmpeg.Dockerfile 'https://ffmpeg\.org/releases/ffmpeg-[0-9.]+\.tar\.xz' "$url"
  replace testmedia/ffmpeg.Dockerfile '"[0-9a-f]{64}  ffmpeg\.tar\.xz"' "\"$ffmpeg_sum  ffmpeg.tar.xz\""
}

# Makes a commit on HEAD with everything that changed in the folder, and sets commit to it.
# GitHub signs what an app creates through the API, if the request names no author.
make_commit() {
  local file tree answer entries=$folder/entries
  git add --update
  while read -r file; do
    jq --null-input --arg path "$file" --rawfile content "$file" \
      '{path: $path, mode: "100644", type: "blob", content: $content}'
  done < <(git diff --cached --name-only) >"$entries"
  tree=$(jq --slurp --arg base "$(git rev-parse 'HEAD^{tree}')" '{base_tree: $base, tree: .}' "$entries" |
    gh api --method POST "repos/$repository/git/trees" --input - --jq .sha)
  if [[ $tree != "$(git write-tree)" ]]; then
    fail "GitHub made another tree than the one here."
  fi
  answer=$(gh api --method POST "repos/$repository/git/commits" -f message="$title" -f tree="$tree" \
    -f "parents[]=$(git rev-parse HEAD)" --jq '"\(.sha) \(.verification.verified)"')
  read -r commit answer <<<"$answer"
  git fetch --quiet --no-tags origin "$commit"
  if [[ $answer != true ]] || ! made_by_bot "$commit"; then
    fail "The commit $commit is not signed by GitHub for $bot, so $branch stays as it was."
  fi
}

# Moves the branch to a commit, or deletes it if there is none. Git refuses if somebody has
# changed it since this run looked at it.
push() {
  git -c credential.helper= -c credential.helper='!gh auth git-credential' \
    push --quiet --force-with-lease="refs/heads/$branch:$head" origin "$1:refs/heads/$branch"
}

propose() {
  local project version checksums='s/^[0-9a-f]{64} /x /'
  if [[ ${BOT:?} != "$bot" ]]; then fail "The app is ${BOT@Q} and not $bot."; fi
  check_pin "${FFMPEG:?}"
  check_pin "${ZLIB:?}"
  wanted="ffmpeg $FFMPEG"$'\n'"zlib $ZLIB"
  fetch
  for project in ffmpeg zlib; do
    version=$(pin_of "$project" "$pinned")
    if newer "${version% *}" "$(pin_of "$project" "$wanted" | cut -d ' ' -f 1)"; then
      fail "main already has $(title_of "$project") ${version% *}. Start a new run instead of an old one."
    fi
  done
  plan
  case $action in
    none) return ;;
    close)
      # First, because this fails if somebody has just pushed. It also closes the pull request.
      push ''
      gh api --silent --method PATCH "repos/$repository/pulls/$pull" -f state=closed
      gh api --silent --method POST "repos/$repository/issues/$pull/comments" -f body="main already has these versions, or they are not published any more."
      return
      ;;
    build)
      if [[ $(sed -E "$checksums" <<<"${SUMS:-}") != "$(sed -E "$checksums" "$sums")" ]]; then
        fail "There are no new checksums, or not those of the same files. Start a new run."
      fi
      # shellcheck disable=SC2086 # Both were checked, and are two words.
      pin $FFMPEG $ZLIB
      echo "$SUMS" >"$sums"
      make_commit
      push "$commit"
      ;;
  esac
  if [[ $pull ]]; then
    gh api --silent --method PATCH "repos/$repository/pulls/$pull" -f title="$title" -f body="$(make_body)"
  else
    gh api --silent --method POST "repos/$repository/pulls" -f title="$title" -f body="$(make_body)" \
      -f head="$branch" -f base=main
  fi
}

announce() {
  local project old version line listed issues marker title seen
  issues=$(gh api --paginate "repos/$repository/issues?state=all&per_page=100&creator=github-actions%5Bbot%5D" \
    --jq '.[] | .title, .body')
  for project in ffmpeg zlib; do
    old=$(pin_of "$project" "$(pins HEAD)")
    old=${old% *}
    list_releases "$project" "$old"
    seen=
    while read -r version _; do
      line=$(line_of "$project" "$version")
      if [[ $line == "$seen" ]] || ! newer "$line" "$(line_of "$project" "$old")"; then continue; fi
      seen=$line
      title="$(title_of "$project") $line is available"
      # Titles can be changed.
      marker="<!-- update-sources: $project $line -->"
      if grep -qF -e "$title" -e "$marker" <<<"$issues"; then
        say "There is an issue already: $title"
        continue
      fi
      say "New issue: $title"
      gh api --silent --method POST "repos/$repository/issues" -f title="$title" -f body="$(
        cat <<END
$(title_of "$project") $version is released, and mediabox has $old. The workflow "Update sources" only proposes updates that fix things. This one needs a person to look at what changes: new and removed parts, the facts of files, the interface that \`module/\` uses, and the license.

To move to it, change the versions with \`scripts/update-sources.sh pin\`, and follow \`docs/build.md\`. Until then, only new versions of the line of $old get a pull request, for as long as the project makes any.

There is only one issue for $line, also after this one is closed.

$marker
END
      )"
    done < <(sort -V <<<"$listed")
  done
}

if [[ $mode == pin ]]; then
  shift
  pin "$@"
  exit
fi

folder=$(mktemp -d)
trap 'rm -rf "$folder"' EXIT
case $mode in
  find)
    fetch
    proposed=
    if [[ $head ]]; then proposed=$(pins "$head"); fi
    ffmpeg=$(choose ffmpeg "$(pin_of ffmpeg "$pinned")" "$(pin_of ffmpeg "$proposed")")
    zlib=$(choose zlib "$(pin_of zlib "$pinned")" "$(pin_of zlib "$proposed")")
    check_pin "$ffmpeg"
    check_pin "$zlib"
    wanted="ffmpeg $ffmpeg"$'\n'"zlib $zlib"
    plan
    # For $GITHUB_OUTPUT.
    printf '%s\n' "action=$action" "ffmpeg=$ffmpeg" "zlib=$zlib"
    ;;
  propose) propose ;;
  announce) announce ;;
esac
