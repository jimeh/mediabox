#!/usr/bin/env bash
# Tests sign-program.sh on Linux, without a certificate and without Apple. The tools of
# macOS are faked. A "program" is a text file, which gets a signature as more lines.
#
#   scripts/sign-program_test.sh             all tests
#   scripts/sign-program_test.sh test_...    only these
#
# The fakes only know what the documentation of the real tools says. "mise run test:signed"
# uses the real codesign, and only a rehearsal of a release uses the real certificate.
# shellcheck disable=SC2329 # The tests are found by their names.
set -euo pipefail
shopt -s inherit_errexit
root=$(cd "$(dirname "$0")/.." && pwd)

# --- The fakes ---

# fault <name>: whether the test wants this to go wrong.
fault() { [[ -f $FAKE/fault && $(<"$FAKE/fault") == "$1" ]]; }

# option <name> <argument...>: prints the value of an option.
option() {
  local name=$1
  shift
  while (($#)); do
    if [[ $1 == "$name" ]]; then
      echo "$2"
      return
    fi
    shift
  done
  echo "the fake ${0##*/} needs $name" >&2
  return 1
}

fake_security() {
  local keychain=${*: -1}
  case $1 in
    create-keychain)
      touch "$keychain"
      printf '    "%s"\n' "$keychain" >>"$FAKE/keychains"
      ;;
    delete-keychain)
      grep -vF "\"$keychain\"" "$FAKE/keychains" >"$FAKE/new" || true
      mv "$FAKE/new" "$FAKE/keychains"
      ;;
    import)
      if [[ $(<"$2") != "the certificate" || $(option -P "$@") != "$PASSWORD" ]]; then
        echo "security: SecKeychainItemImport: MAC verification failed" >&2
        exit 1
      fi
      cp "$2" "$(option -k "$@")"
      ;;
    list-keychains)
      if [[ $* != *" -s "* ]]; then
        cat "$FAKE/keychains"
      else
        printf '    "%s"\n' "${@:5}" >"$FAKE/keychains"
      fi
      ;;
    find-identity)
      [[ $* == "find-identity -v -p codesigning $keychain" && -s $keychain ]]
      cat "$FAKE/identities"
      ;;
    set-keychain-settings | unlock-keychain | set-key-partition-list) ;;
    *) exit 1 ;;
  esac
}

fake_codesign() {
  local program=${*: -1}
  local identity flags=
  case $* in
    *--sign*)
      if fault sign; then
        echo "$program: A timestamp was expected but was not found." >&2
        exit 1
      fi
      identity=$(option --sign "$@")
      if [[ $identity == - ]]; then flags=adhoc; fi
      if [[ $(option --options "$@") == runtime ]] && ! fault runtime; then flags+=${flags:+,}runtime; fi
      sed -i '/^signature/,$d' "$program"
      {
        echo signature
        echo "Identifier=$(if fault identifier; then echo a.out; else option --identifier "$@"; fi)"
        echo "CodeDirectory v=20500 size=9 flags=0x10000(${flags:-none}) hashes=9+7 location=embedded"
        if [[ $identity != - ]]; then
          grep -qF "\"$(option --keychain "$@")\"" "$FAKE/keychains"
          grep -F "$identity" "$FAKE/identities" | sed -E 's/^[^"]*"(.*)"$/Authority=\1/'
          if [[ $* == *" --timestamp "* ]] && ! fault timestamp; then echo "Timestamp=31 Dec 2026 at 12:00:00"; fi
          if fault team; then echo TeamIdentifier=ABCDE123456; else echo TeamIdentifier=ABCDE12345; fi
        fi
        echo entitlements
        if fault entitlements; then
          sed 's|</dict>|<key>com.apple.security.cs.allow-jit</key><true/></dict>|' "$(option --entitlements "$@")"
        elif ! fault no-entitlements; then
          cat "$(option --entitlements "$@")"
        fi
      } >>"$program"
      ;;
    *--check-notarization*)
      # It takes a moment until Apple knows it.
      echo asked >>"$FAKE/asked"
      if fault notarized || (($(wc -l <"$FAKE/asked") < 3)) || ! grep -qF "$(sha256sum <"$program")" "$FAKE/notarized"; then
        echo "test-requirement: code failed to satisfy specified code requirement(s)" >&2
        exit 3
      fi
      ;;
    "--verify --strict "*) if fault verify; then exit 1; fi ;;
    "--display --verbose=4 "*) sed -n '/^signature/,/^entitlements/p' "$program" >&2 ;;
    "--display --entitlements - --xml "*) sed '1,/^entitlements/d' "$program" ;;
    *) exit 1 ;;
  esac
}

fake_xcrun() {
  local submission
  [[ $1 == notarytool && $(option --key-id "$@") == key-id && $(option --issuer "$@") == issuer ]]
  [[ $(<"$(option --key "$@")") == "$KEY" ]]
  if [[ $2 == log ]]; then
    echo "the log of $3"
    return
  fi
  [[ $2 == submit && $* == *" --wait --timeout 45m --output-format json" ]]
  submission=$(mktemp -d "$FAKE/submission.XXXXXX")
  python3 -I -m zipfile -e "$3" "$submission"
  for file in "$submission"/*/*; do sha256sum <"$file"; done >"$FAKE/notarized"
  # The real one can also succeed for programs that Apple refused.
  cat "$FAKE/answer"
  if fault timeout; then exit 1; fi
}

fake() {
  if [[ ${MACOS_CERTIFICATE+set}${MACOS_CERTIFICATE_PASSWORD+set}${NOTARY_KEY+set} ]]; then
    echo "$1 got a secret with its environment" >>"$FAKE/leaks"
  fi
  case $1 in
    security | codesign | xcrun) "fake_$1" "${@:2}" ;;
    uname) echo Darwin ;;
    # The first line of a "program" stands for its header.
    lipo) if fault lipo; then echo "x86_64 arm64"; else sed -n '1s/^program for //p' "$3"; fi ;;
    plutil)
      [[ $* == "plutil -convert json -o - "* ]]
      python3 -I -c 'import json, plistlib, sys; print(json.dumps(plistlib.load(open(sys.argv[1], "rb"))))' "$6"
      ;;
    sleep) ;;
    # Only for release-program.sh, which gets no answer.
    gh) exit 1 ;;
    *) exit 1 ;;
  esac
}

readonly tools="security codesign xcrun uname lipo plutil sleep gh"
if [[ " $tools " == *" ${0##*/} "* ]]; then
  fake "${0##*/}" "$@"
  exit
fi

# --- Helpers ---

base=$(mktemp -d)
trap 'rm -rf "$base"' EXIT
mkdir "$base/bin"
for name in $tools; do ln -s "$root/scripts/sign-program_test.sh" "$base/bin/$name"; done
export PATH=$base/bin:$PATH
readonly amd64=mediabox_0.2.0_darwin_amd64.tar.gz
readonly arm64=mediabox_0.2.0_darwin_arm64.tar.gz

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

sign_program() { "$root/scripts/sign-program.sh" "$@"; }
sign() { sign_program "$work/release" "$work/signed"; }
list() { (cd "$work/release" && sha256sum -- mediabox_* >SHA256SUMS); }
identities() { printf '  %s\n' "$@" "$# valid identities found" >"$FAKE/identities"; }

# identity <number> <digit of its checksum> [name]
identity() { echo "$1) $(printf '%040d' 0 | tr 0 "$2") \"${3:-Developer ID Application: A Person (ABCDE12345)}\""; }

# program_of <archive> <folder>
program_of() { tar -xzOf "$2/$1" mediabox; }

# Begins a test in which "release-program.sh prepare" is done.
begin() {
  export FAKE=$work/fake TMPDIR=$work/temporary
  mkdir -p "$FAKE" "$TMPDIR" "$work/release"
  : >"$work/err"
  local target contents
  for target in {linux,darwin}_{amd64,arm64}; do
    contents=$work/contents/$target
    mkdir -p "$contents/LICENSES"
    echo "program for $([[ $target == *_amd64 ]] && echo x86_64 || echo arm64)" >"$contents/mediabox"
    chmod +x "$contents/mediabox"
    echo license | tee "$contents/LICENSE" >"$contents/LICENSES/MIT.txt"
    # As the linker of Go does.
    if [[ $target == darwin_arm64 ]]; then printf 'signature\nIdentifier=a.out\n' >>"$contents/mediabox"; fi
    python3 -I "$root/scripts/pack-program.py" "$work/release/mediabox_0.2.0_$target.tar.gz" 1700000000 "$contents"
  done
  for target in windows_{amd64,arm64}; do echo "$target" >"$work/release/mediabox_0.2.0_$target.zip"; done
  list

  echo '    "/home/person/login.keychain-db"' | tee "$FAKE/keychains" >"$work/keychains"
  identities "$(identity 1 A)"
  echo '{"id": "id-of-apple", "status": "Accepted", "message": "Processing complete"}' >"$FAKE/answer"
  # shellcheck disable=SC2016 # The dollar belongs to the password.
  export PASSWORD=' pass $word"' KEY=$'-----BEGIN PRIVATE KEY-----\nprivate\n-----END PRIVATE KEY-----'
  MACOS_CERTIFICATE=$(echo "the certificate" | base64)
  export MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD=$PASSWORD NOTARY_KEY=$KEY
  export NOTARY_KEY_ID=key-id NOTARY_ISSUER_ID=issuer APPLE_TEAM_ID=ABCDE12345
}

# Whatever happened, nothing secret is left or was shown.
expect_clean() {
  expect "the temporary files" "$(ls -A "$TMPDIR")" ""
  expect "the list of keychains" "$(<"$FAKE/keychains")" "$(<"$work/keychains")"
  expect "a leak" "$(cat "$FAKE/leaks" 2>/dev/null || true)" ""
  local secret
  for secret in "$PASSWORD" private "$(base64 <<<"the certificate")" "the certificate"; do
    if grep -qF -- "$secret" "$work/out" "$work/err"; then not_ok "the output has a secret: $secret"; fi
  done
}

# expect_failure <text>: runs it, and expects that it leaves no file.
expect_failure() {
  must_fail sign
  expect_error "$1"
  expect "what is left" "$(find "$work" -maxdepth 2 -path "$work/signed*")" ""
  expect_clean
}

# --- Success ---

test_the_new_folder_is_a_release_with_two_signed_programs() {
  local archive name
  must sign
  expect_clean
  expect "the last lines" "$(tail -n 6 "$work/out")" "$(<"$work/signed/SHA256SUMS")"
  for name in "$work"/release/*; do
    name=${name##*/}
    case $name in
      SHA256SUMS | *_darwin_*) ;;
      *) must cmp "$work/release/$name" "$work/signed/$name" ;;
    esac
  done
  for archive in "$amd64" "$arm64"; do
    program_of "$archive" "$work/signed" >"$work/program"
    must grep -x 'TeamIdentifier=ABCDE12345' "$work/program"
    must grep '^Timestamp=' "$work/program"
    expect "the names of $archive" "$(grep '^Identifier' "$work/program")" "Identifier=mediabox"
    must grep -F "$(sha256sum <"$work/program")" "$FAKE/notarized"
    # Also the same times, permissions and other files. Only the size of the program differs.
    expect "the files of $archive" "$(files_of "$work/signed/$archive")" "$(files_of "$work/release/$archive")"
    expect "a license" "$(tar -xzOf "$work/signed/$archive" LICENSES/MIT.txt)" license
  done
  expect "the programs that Apple got" "$(wc -l <"$FAKE/notarized")" 2
  expect "the permissions" "$(stat -c %a "$work/signed" "$work/signed/$amd64" | xargs)" "755 644"

  # publish accepts the folder, and only then asks GitHub for the tag, which is faked.
  must_fail "$root/scripts/release-program.sh" publish v0.2.0 "$(printf '%040d' 0)" "$work/signed"
  expect_error "GitHub did not say what the tag v0.2.0 points to"
}

files_of() { tar -tvzf "$1" | awk '{ if ($6 == "mediabox") $3 = ""; print }'; }

# The script compares the programs with this file, so only this notices a change of it.
test_there_is_only_one_entitlement() {
  expect "the entitlements" "$(plutil -convert json -o - "$root/scripts/entitlements.plist")" \
    '{"com.apple.security.cs.allow-unsigned-executable-memory": true}'
}

test_an_empty_folder_and_a_relative_name_are_fine() {
  cd "$work"
  mkdir signed
  must sign_program release signed/
  expect "the files" "$(ls -A signed)" "$(ls -A release)"
  expect_clean
}

test_ad_hoc_needs_no_values_and_only_one_archive() {
  unset MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD APPLE_TEAM_ID NOTARY_KEY NOTARY_KEY_ID NOTARY_ISSUER_ID
  find "$work/release" -type f ! -name "$arm64" -delete
  list
  must sign_program --ad-hoc "$work/release" "$work/signed"
  expect "the files" "$(find "$work/signed" -type f -printf '%f\n' | LC_ALL=C sort | xargs)" "SHA256SUMS $arm64"
  must grep -F 'flags=0x10000(adhoc,runtime)' <(program_of "$arm64" "$work/signed")
  expect "what Apple was asked" "$(cat "$FAKE/asked" "$FAKE/notarized" 2>/dev/null || true)" ""
  expect_clean
}

# --- Wrong input ---

test_it_names_every_missing_value() {
  local name value
  for name in MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD APPLE_TEAM_ID NOTARY_KEY NOTARY_KEY_ID NOTARY_ISSUER_ID; do
    value=${!name}
    export "$name="
    expect_failure "These values are empty: $name. "
    export "$name=$value"
  done
  unset MACOS_CERTIFICATE NOTARY_ISSUER_ID
  expect_failure "These values are empty: MACOS_CERTIFICATE NOTARY_ISSUER_ID. "
}

test_it_refuses_a_wrong_folder() {
  local change text number=0
  mv "$work/release" "$work/right"
  while IFS='|' read -r change text; do
    number=$((number + 1))
    cp -R "$work/right" "$work/wrong$number"
    (cd "$work/wrong$number" && bash -c "$change")
    ln -sfn "$work/wrong$number" "$work/release"
    expect_failure "$text"
  done <<END_OF_CHANGES
echo x >>$amd64|SHA256SUMS does not have the checksums
echo x >>mediabox_0.2.0_linux_amd64.tar.gz|SHA256SUMS does not have the checksums
touch other|does not list exactly the files
rm $amd64|does not list exactly the files
sed -i 1d SHA256SUMS|does not list exactly the files
rm $amd64; sed -i /darwin_amd64/d SHA256SUMS|There are 0 archives for darwin_amd64
cp $amd64 mediabox_0.1.0_darwin_amd64.tar.gz; sha256sum mediabox* >SHA256SUMS|There are 2 archives for darwin_amd64
rm $amd64 $arm64; sha256sum mediabox* >SHA256SUMS|There is no archive for macOS
END_OF_CHANGES
}

test_it_refuses_an_archive_without_a_program() {
  tar -czf "$work/release/$arm64" -C "$work/contents/darwin_arm64" LICENSE
  list
  expect_failure "There is no program in $arm64"
}

test_it_never_changes_a_folder_with_files() {
  mkdir "$work/signed"
  echo mine >"$work/signed/file"
  must_fail sign
  expect_error "The new folder is not empty"
  expect "the files" "$(ls -A "$work/signed")" file
  must_fail sign_program --adhoc "$work/release" "$work/other"
  expect_error "usage:"
}

# --- The certificate ---

test_it_refuses_a_wrong_certificate() {
  MACOS_CERTIFICATE_PASSWORD=wrong expect_failure "MACOS_CERTIFICATE cannot be opened"
  MACOS_CERTIFICATE='***' expect_failure "MACOS_CERTIFICATE is not valid Base64"
  APPLE_TEAM_ID='.*' expect_failure "APPLE_TEAM_ID does not have ten"
}

test_it_needs_exactly_one_identity() {
  local text="does not have exactly one valid certificate"
  identities
  expect_failure "$text"
  identities "$(identity 1 A)" "$(identity 2 B)"
  expect_failure "$text"
  identities "$(identity 1 A "Developer ID Application: A Person (ZZZZZ12345)")"
  expect_failure "$text"
  identities "$(identity 1 A "Apple Development: A Person (ABCDE12345)")"
  expect_failure "$text"
  # Others do not count.
  identities "$(identity 1 A "Apple Development: A Person (ABCDE12345)")" "$(identity 2 B)"
  must sign
  expect_clean
}

# --- Apple ---

test_only_the_status_accepted_passes() {
  local answer
  for answer in '{"id": "id-of-apple", "status": "Invalid", "message": "Processing complete"}|"Invalid"' \
    '{"id": "id-of-apple", "status": "In Progress"}|"In Progress"' \
    '{"id": "id-of-apple", "status": "accepted"}|"accepted"' \
    '{"id": "id-of-apple", "message": "Accepted"}|"unknown"'; do
    echo "${answer%|*}" >"$FAKE/answer"
    expect_failure "The status is ${answer#*|}"
    expect_error "${answer%|*}"
    expect_error "the log of id-of-apple"
  done
  for answer in "" Accepted '"Accepted"' '["Accepted"]'; do
    echo "$answer" >"$FAKE/answer"
    expect_failure 'The status is "unknown"'
  done
}

test_the_exit_code_of_notarytool_does_not_count() {
  echo timeout >"$FAKE/fault"
  echo '{"id": "id-of-apple", "status": "In Progress"}' >"$FAKE/answer"
  expect_failure 'The status is "In Progress"'
  echo '{"id": "id-of-apple", "status": "Accepted"}' >"$FAKE/answer"
  must sign
}

# --- The signature ---

test_it_checks_the_programs_that_it_packed() {
  local name text
  while IFS='|' read -r name text; do
    : >"$FAKE/asked"
    echo "$name" >"$FAKE/fault"
    expect_failure "$text"
  done <<END_OF_FAULTS
sign|codesign did not sign the program of $amd64
verify|The signature of the program is not valid
runtime|does not have the hardened runtime
identifier|does not call the program mediabox
entitlements|does not have exactly the entitlements
no-entitlements|does not have exactly the entitlements
lipo|is for "x86_64 arm64" and not for x86_64
team|has no line with TeamIdentifier=ABCDE12345
timestamp|has no line with Timestamp=
notarized|macOS does not find the notarization
END_OF_FAULTS
  expect "how often Apple was asked" "$(wc -l <"$FAKE/asked")" 10
  # The same without a fault, so that each failure above has its reason.
  echo none >"$FAKE/fault"
  must sign
}

# It would run on Apple silicon, so no other test would find it.
test_it_refuses_the_program_of_another_architecture() {
  cp "$work/release/$amd64" "$work/release/$arm64"
  list
  expect_failure "The program of $arm64 is for \"x86_64\" and not for arm64"
}

# --- The new folder ---

# For example because the disk is full.
test_a_copy_that_breaks_off_leaves_no_files() {
  mkdir "$work/late"
  cat >"$work/late/cat" <<END
#!/usr/bin/env bash
if [[ \$1 == */signed/mediabox_0.2.0_windows_arm64.zip ]]; then
  echo "No space left on device" >&2
  exit 1
fi
exec $(type -P cat) "\$@"
END
  chmod +x "$work/late/cat"
  PATH=$work/late:$PATH expect_failure "No space left on device"
}

# --- Run them ---

# run_test <function>: in its own folder.
run_test() {
  work=$base/$1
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
  sed 's/^/    /' "$base/${tests[i]}.log"
done
exit "$failed"
