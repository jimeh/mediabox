#!/usr/bin/env bash
# Signs the program mediabox in the archives for macOS, and has Apple notarize it. Needs
# macOS with the tools of Xcode. It never runs a program of an archive.
#
#   scripts/sign-program.sh <folder> <new folder>
#       signs with the Developer ID in the environment macos-signing. These variables have
#       its values, see "Sign the macOS programs" in docs/build.md:
#         MACOS_CERTIFICATE, MACOS_CERTIFICATE_PASSWORD, APPLE_TEAM_ID
#         NOTARY_KEY, NOTARY_KEY_ID, NOTARY_ISSUER_ID
#   scripts/sign-program.sh --ad-hoc <folder> <new folder>
#       signs without an identity and without Apple, and needs no values. macOS applies the
#       same hardened runtime to the program. Only for tests
#
# The first folder is that of "release-program.sh prepare". The second one must be new or
# empty. It gets all archives, of which only those for macOS are different, and a new
# SHA256SUMS. After a failure, it has no files.
#
# All of this file has to be valid for the Bash 3.2 of macOS.
set -euo pipefail

# From here on, no program that this starts gets them with its environment.
export -n MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD NOTARY_KEY

ad_hoc=
if [[ ${1:-} == --ad-hoc ]]; then
  ad_hoc=yes
  shift
fi
if (($# != 2)) || [[ ! $1 || ! $2 || $1 == -* || $2 == -* ]]; then
  echo "usage: scripts/sign-program.sh [--ad-hoc] <folder> <new folder>" >&2
  exit 2
fi

say() { echo "$*" >&2; }

fail() {
  say "$@"
  exit 1
}

if [[ $(uname -s) != Darwin ]]; then fail "Only macOS has the tools to sign its programs."; fi
if [[ ! $ad_hoc ]]; then
  missing=
  for name in MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD APPLE_TEAM_ID NOTARY_KEY NOTARY_KEY_ID NOTARY_ISSUER_ID; do
    if [[ ! ${!name:-} ]]; then missing+=" $name"; fi
  done
  if [[ $missing ]]; then
    fail "These values are empty:$missing. The environment macos-signing has to have them, see \"Sign the macOS programs\" in docs/build.md."
  fi
  if [[ ! $APPLE_TEAM_ID =~ ^[A-Z0-9]{10}$ ]]; then fail "APPLE_TEAM_ID does not have ten capital letters and digits."; fi
fi

folder=$(cd "$1" && pwd)
new=$2
if [[ $new != /* ]]; then new=$PWD/$new; fi
while [[ $new == */ ]]; do new=${new%/}; done
if [[ -L $new || (-e $new && ! -d $new) ]]; then fail "The new folder is something else than a folder."; fi
if [[ -d $new && $(ls -A "$new") ]]; then fail "The new folder is not empty."; fi
cd "$(dirname "$0")/.."

export LC_ALL=C # sorts the same everywhere
readonly entitlements=scripts/entitlements.plist

# --- The archives ---

listed=$(cut -c 67- "$folder/SHA256SUMS")
found=$(ls -A "$folder")
if ! diff <(printf '%s\n' SHA256SUMS "$listed" | sort) <(sort <<<"$found") >&2; then
  fail "SHA256SUMS does not list exactly the files in the folder."
fi
(cd "$folder" && shasum -a 256 --check --strict SHA256SUMS >&2) ||
  fail "SHA256SUMS does not have the checksums of the files."

names=()
archives=()
while read -r name; do
  names+=("$name")
  case $name in
    mediabox_*_darwin_amd64.tar.gz | mediabox_*_darwin_arm64.tar.gz) archives+=("$name") ;;
  esac
done <<<"$listed"
if ((! ${#archives[@]})); then fail "There is no archive for macOS in the folder."; fi
if [[ ! $ad_hoc ]]; then
  for platform in darwin_amd64 darwin_arm64; do
    count=$(grep -c "_$platform\.tar\.gz\$" <<<"$listed" || true)
    if [[ $count != 1 ]]; then fail "There are $count archives for $platform in the folder, and not one."; fi
  done
fi

umask 077
work=$(mktemp -d)
keychain=
staging=
finish() {
  # This also removes it from the list of keychains.
  if [[ $keychain ]]; then security delete-keychain "$keychain" 2>/dev/null || true; fi
  rm -rf "$work"
  if [[ $staging ]]; then rm -rf "$staging"; fi
}
trap finish EXIT

# --- The identity ---

# Makes a keychain with a random password, only for this run, and sets identity to the
# certificate in it.
open_keychain() {
  local password listed name
  local keychains=()
  base64 --decode <<<"$MACOS_CERTIFICATE" >"$work/certificate.p12" || fail "MACOS_CERTIFICATE is not valid Base64."
  printf '%s\n' "$NOTARY_KEY" >"$work/notary.p8"
  unset MACOS_CERTIFICATE NOTARY_KEY

  password=$(openssl rand -hex 32)
  keychain=$work/signing.keychain-db
  security create-keychain -p "$password" "$keychain"
  security set-keychain-settings -lut 21600 "$keychain"
  security unlock-keychain -p "$password" "$keychain"
  security import "$work/certificate.p12" -k "$keychain" -f pkcs12 \
    -P "$MACOS_CERTIFICATE_PASSWORD" -T /usr/bin/codesign >/dev/null ||
    fail "MACOS_CERTIFICATE cannot be opened. It is not a .p12 file, or MACOS_CERTIFICATE_PASSWORD is not its password."
  unset MACOS_CERTIFICATE_PASSWORD
  rm "$work/certificate.p12"
  # Without this, codesign asks a person for the permission to use the key.
  security set-key-partition-list -S apple-tool:,apple: -k "$password" "$keychain" >/dev/null

  # codesign finds the certificates between this one and that of Apple only in the
  # listed keychains. Those of the user stay in the list.
  listed=$(security list-keychains -d user)
  keychains=("$keychain")
  while read -r name; do
    if [[ $name == \"*\" && $name != "\"$keychain\"" ]]; then
      name=${name#\"}
      keychains+=("${name%\"}")
    fi
  done <<<"$listed"
  security list-keychains -d user -s "${keychains[@]}"

  # With -v, it only lists valid certificates.
  identity=$(security find-identity -v -p codesigning "$keychain" |
    sed -nE "s/^ *[0-9]+\) ([0-9A-F]+) \"Developer ID Application: .* \($APPLE_TEAM_ID\)\"\$/\1/p")
  if [[ ! $identity =~ ^[0-9A-F]{40}$ ]]; then
    fail "MACOS_CERTIFICATE does not have exactly one valid certificate of the type Developer ID Application" \
      "for the team $APPLE_TEAM_ID. It can have expired, or be of another type or team."
  fi
}

identity=-
options=()
if [[ ! $ad_hoc ]]; then
  open_keychain
  options=(--keychain "$keychain" --timestamp)
fi

# --- Sign ---

mkdir "$work"/{unpacked,submission,signed,checked}
for archive in "${archives[@]}"; do
  echo "Signing the program of $archive"
  contents=$work/unpacked/${archive%.tar.gz}
  program=$contents/mediabox
  mkdir "$contents"
  tar -xzf "$folder/$archive" -C "$contents"
  if [[ ! -f $program || -L $program ]]; then fail "There is no program in $archive."; fi
  # Every file of the archive has the same time.
  seconds=$(python3 -I -c 'import os, sys; print(int(os.stat(sys.argv[1]).st_mtime))' "$program")
  # The linker of Go signs the program for arm64 too, and calls it a.out.
  codesign --force --sign "$identity" ${options[@]+"${options[@]}"} --options runtime --identifier mediabox \
    --entitlements "$entitlements" "$program" || fail "codesign did not sign the program of $archive."
  python3 -I scripts/pack-program.py "$work/signed/$archive" "$seconds" "$contents"
  mkdir "$work/submission/${archive%.tar.gz}"
  cp "$program" "$work/submission/${archive%.tar.gz}/"
done

# --- Notarize ---

notarize() {
  local status id
  local key=(--key "$work/notary.p8" --key-id "$NOTARY_KEY_ID" --issuer "$NOTARY_ISSUER_ID")
  echo "Waiting for Apple to notarize the programs"
  python3 -I scripts/pack-program.py "$work/submission.zip" "$seconds" "$work/submission"
  # Only the status decides, because notarytool can succeed for programs that Apple refused.
  xcrun notarytool submit "$work/submission.zip" "${key[@]}" --wait --timeout 45m --output-format json \
    >"$work/result.json" || true
  status=$(jq --raw-output '.status // empty' "$work/result.json" 2>/dev/null) || status=
  if [[ $status == Accepted ]]; then return; fi
  cat "$work/result.json" >&2
  id=$(jq --raw-output '.id // empty' "$work/result.json" 2>/dev/null) || id=
  if [[ $id ]]; then xcrun notarytool log "$id" "${key[@]}" >&2 || true; fi
  fail "Apple did not notarize the programs. The status is \"${status:-unknown}\"."
}
if [[ ! $ad_hoc ]]; then notarize; fi

# --- Check what is in the new archives ---

# as_json <file>: prints a property list in a form that can be compared.
as_json() { plutil -convert json -o - "$1" | jq --sort-keys .; }

# check_identity <program> <signature>: checks what an ad hoc signature does not have.
check_identity() {
  local line
  for line in "TeamIdentifier=$APPLE_TEAM_ID\$" "Authority=Developer ID Application: " "Timestamp="; do
    if ! grep -q "^$line" <<<"$2"; then
      say "$2"
      fail "The signature of the program has no line with ${line%\$}."
    fi
  done
  # This asks Apple, whose answer can take a moment after the notarization.
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if codesign --verify --strict --check-notarization -R=notarized "$1" 2>"$work/answer"; then return; fi
    sleep 6
  done
  cat "$work/answer" >&2
  fail "macOS does not find the notarization of the program."
}

wanted=$(as_json "$entitlements")
for archive in "${archives[@]}"; do
  echo "Checking the program of $archive"
  contents=$work/checked/${archive%.tar.gz}
  program=$contents/mediabox
  mkdir "$contents"
  tar -xzf "$work/signed/$archive" -C "$contents"
  codesign --verify --strict "$program" || fail "The signature of the program is not valid."
  signature=$(codesign --display --verbose=4 "$program" 2>&1)
  if ! grep -qE '^CodeDirectory .* flags=[^ ]*[(,]runtime[,)]' <<<"$signature"; then
    say "$signature"
    fail "The program does not have the hardened runtime."
  fi
  if ! grep -qx 'Identifier=mediabox' <<<"$signature"; then
    say "$signature"
    fail "The signature does not call the program mediabox."
  fi
  codesign --display --entitlements - --xml "$program" >"$work/entitlements" 2>/dev/null || true
  got=$(as_json "$work/entitlements") || got=
  if [[ $got != "$wanted" ]]; then
    say "$got"
    fail "The program does not have exactly the entitlements of $entitlements."
  fi
  # An Intel program would also run on Apple silicon, so no test would notice it.
  machine=arm64
  if [[ $archive == *_amd64.tar.gz ]]; then machine=x86_64; fi
  got=$(lipo -archs "$program")
  if [[ $got != "$machine" ]]; then fail "The program of $archive is for \"$got\" and not for $machine."; fi
  if [[ ! $ad_hoc ]]; then check_identity "$program" "$signature"; fi
done

# --- The new folder ---

for name in "${names[@]}"; do
  if [[ ! -f $work/signed/$name ]]; then cp "$folder/$name" "$work/signed/$name"; fi
done
# The Bash of macOS would go on after a subshell that failed.
(cd "$work/signed" && shasum -a 256 -- "${names[@]}" >"$work/SHA256SUMS") || fail "The new checksums could not be made."
mv "$work/SHA256SUMS" "$work/signed/"

# Renamed when it is complete, so that a failure of the copy leaves no files either.
umask 022
mkdir -p "$(dirname "$new")"
staging=$(mktemp -d "$new.XXXXXX")
cat "$work/signed/SHA256SUMS" >"$staging/SHA256SUMS"
for name in "${names[@]}"; do cat "$work/signed/$name" >"$staging/$name"; done
chmod 755 "$staging"
echo "The files with the signed programs:"
cat "$staging/SHA256SUMS"
if [[ -d $new ]]; then rmdir "$new"; fi
mv "$staging" "$new"
