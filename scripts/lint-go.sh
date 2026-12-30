#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/platforms.sh

go mod tidy -diff

# golangci-lint accepts these comments, also with "all" after another linter,
# and they would bypass the exceptions in .golangci.yml. git grep exits with 1
# if it finds nothing.
found=0
git grep --untracked -niE \
  'nolint:([^/]*[,[:space:]])?(all|forbidigo)([^[:alnum:]-]|$)' -- '*.go' || found=$?
if [[ $found == 0 ]]; then
  echo "Name each linter in a nolint comment, and change .golangci.yml instead of ignoring forbidigo." >&2
  exit 1
elif [[ $found != 1 ]]; then
  exit "$found"
fi

# The linters silently skip a file if its name or build tag excludes it, but
# another build may still compile it. So every Go file, except those in testdata
# and nested modules, must be in the build of a platform.
except=(':(exclude,glob)**/testdata/**')
while IFS= read -r nested; do
  except+=(":(exclude)${nested%/go.mod}")
done < <(git ls-files --cached --others --exclude-standard -- '*/go.mod')
export LC_ALL=C
files=$(git -c core.quotePath=false ls-files --cached --others --exclude-standard -- '*.go' "${except[@]}" | sort -u)

module=$(go list -m)
# Git still lists a file that was deleted but not committed.
linted=$(git -c core.quotePath=false ls-files --deleted)
for platform in "${platforms[@]}"; do
  # shellcheck disable=SC2016 # These are variables of the Go template.
  linted+=$'\n'$(GOOS=${platform%/*} GOARCH=${platform#*/} go list -f '
{{- $package := .ImportPath}}
{{- range .GoFiles}}{{$package}}/{{.}}{{"\n"}}{{end}}
{{- range .TestGoFiles}}{{$package}}/{{.}}{{"\n"}}{{end}}
{{- range .XTestGoFiles}}{{$package}}/{{.}}{{"\n"}}{{end}}' ./... | sed "s|^$module/||")
done

# Not sorted inside <(...), where Bash ignores errors.
linted=$(sort -u <<<"$linted")
unlinted=$(comm -23 <(echo "$files") <(echo "$linted"))
if [[ -n $unlinted ]]; then
  printf 'No linter run includes these files. Change their build tag or name:\n%s\n' "$unlinted" >&2
  exit 1
fi

# One after another, because golangci-lint holds a global lock.
failed=0
for platform in "${platforms[@]}"; do
  echo "golangci-lint for $platform"
  GOOS=${platform%/*} GOARCH=${platform#*/} \
    golangci-lint run --allow-serial-runners || failed=1
done
exit "$failed"
