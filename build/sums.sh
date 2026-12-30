#!/usr/bin/env bash
# Writes internal/embedded/SHA256SUMS from the files that build.sh made, or compares them with it.
# It has the compressed files and what is in them.
#
#   build/sums.sh           writes the checksums, needs the files of all platforms
#   build/sums.sh --check   compares, and names what is different or missing
#   build/sums.sh --check linux_amd64 ...  only the module and these
set -euo pipefail
cd "$(dirname "$0")/.."

readonly sums=internal/embedded/SHA256SUMS
files=(
  module/mediabox.wasm
  linux_amd64/mediabox linux_arm64/mediabox
  darwin_amd64/mediabox darwin_arm64/mediabox
  windows_amd64/mediabox.exe windows_arm64/mediabox.exe
)

print_sums() {
  local file target digest
  for file in "${files[@]}"; do
    target=internal/embedded/files/$file
    if [[ ! -f $target.gz ]]; then
      echo "$target.gz is missing, run build/build.sh" >&2
      return 1
    fi
    digest=$(sha256sum <"$target.gz")
    echo "${digest%% *}  $target.gz"
    digest=$(gzip --decompress --stdout "$target.gz" | sha256sum)
    echo "${digest%% *}  $target"
  done
}

case ${1:-} in
  '')
    print_sums >"$sums.new" || {
      rm -f "$sums.new"
      exit 1
    }
    mv "$sums.new" "$sums"
    ;;
  --check)
    shift
    expected=$(<"$sums")
    if (($#)); then
      only=$(printf '/%s/|' module "$@")
      mapfile -t files < <(printf '/%s\n' "${files[@]}" | grep -E "${only%|}" | cut -c 2-)
      expected=$(grep -E "${only%|}" "$sums")
    fi
    found=$(print_sums)
    if ! diff - <(echo "$found") <<<"$expected"; then
      echo "the built files are not those of $sums" >&2
      exit 1
    fi
    ;;
  *)
    echo "usage: build/sums.sh [--check [target...]]" >&2
    exit 2
    ;;
esac
