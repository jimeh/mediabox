# shellcheck shell=bash
# Sourced by the scripts that look at the code once for each platform, because
# Go tools skip files that are meant for another one.
# shellcheck disable=SC2034 # The scripts use it.
platforms=(
  linux/amd64 linux/arm64
  darwin/amd64 darwin/arm64
  windows/amd64 windows/arm64
)
export CGO_ENABLED=0
