#!/usr/bin/env bash
# Packs the program mediabox for this Mac as a release does, signs it without an identity,
# and runs it. So it has the same hardened runtime and entitlements as in a release.
#
# All changes have to be committed. BUILT_FILES is as for build-program.sh. Valid for the
# Bash 3.2 of macOS.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
case $(uname -s):$(uname -m) in
  Darwin:arm64) platform=darwin_arm64 ;;
  Darwin:x86_64) platform=darwin_amd64 ;;
  *)
    echo "This needs a Mac." >&2
    exit 1
    ;;
esac
tag=v$(jq --exit-status --raw-output '."."' "$root/.github/.release-please-manifest.json")

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$root/scripts/release-program.sh" prepare "$tag" "$work/release" "$platform"
"$root/scripts/sign-program.sh" --ad-hoc "$work/release" "$work/signed"
"$root/scripts/release-program.sh" test "$tag" "$work/signed"

# Without it, macOS can also allow what the entitlement is for.
csrutil status || true
echo "Only with System Integrity Protection enabled does this show that the entitlement is enough."
