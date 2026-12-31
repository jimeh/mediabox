#!/usr/bin/env bash
# Fails if a module could ask its host for anything else than agreed.
#   check-module.sh <module>
set -euo pipefail

expected='import mediabox.read (i64, i32, i32) -> i32
import mediabox.record (i32, i32, i32) -> i32
import mediabox.warn (i32, i32, i32) -> nil
export _initialize () -> nil
export memory
export parameters () -> i32
export run (i32, i32, i64, i64, i64, i64) -> i32
memory max=16384'

found=$(wasm-objdump --details "$1" | awk '
  # A line that does not start with a space starts a section, such as "Type[12]:".
  /^[A-Z]/ { section = $1; sub(/[^A-Za-z].*/, "", section); next }
  function between(open, close_) { return substr($0, index($0, open) + 1, index($0, close_) - index($0, open) - 1) }
  section == "Type" { type = $0; sub(/^.*\] /, "", type); types[between("[", "]")] = type }
  section == "Import" {
    signature = $0; sub(/^.*sig=/, "", signature); sub(/ .*/, "", signature)
    if ($2 ~ /^func/) print "import " $NF " " types[signature]; else print "import " $0
  }
  section == "Function" { signature = $0; sub(/^.*sig=/, "", signature); sub(/ .*/, "", signature); functions[between("[", "]")] = types[signature] }
  section == "Memory" && $2 ~ /^memory/ { print "memory " $NF }
  section == "Start" { print "start " $0 }
  section == "Export" {
    name = $NF; gsub(/"/, "", name)
    print "export " name ($2 ~ /^func/ ? " " functions[between("[", "]")] : $2 ~ /^memory/ ? "" : " " $2)
  }')

if ! diff <(sort <<<"$expected") <(sort <<<"$found"); then
  echo "$1 does not have the imports, exports and memory that were agreed" >&2
  exit 1
fi
