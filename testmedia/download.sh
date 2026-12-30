# shellcheck shell=bash
# download <SHA-256> <file> <address>: gets the file unless it is there. It has
# its name only once it is complete and has the right content.
download() {
  if [ ! -f "$2" ]; then
    curl -fsSL --retry 2 -o "$2.part" "$3"
    echo "$1  $2.part" | sha256sum -c --quiet -
    mv "$2.part" "$2"
  fi
  echo "$1  $2" | sha256sum -c --quiet -
}
