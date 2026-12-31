#!/usr/bin/env bash
# Tests set-up-signing.sh without the network. gh and op are faked: "GitHub" is a JSON file
# with the environment, and the item of 1Password is a folder with a file for each field.
#
#   scripts/set-up-signing_test.sh             all tests
#   scripts/set-up-signing_test.sh test_...    only these
# shellcheck disable=SC2329 # The tests are found by their names.
set -euo pipefail
shopt -s inherit_errexit
root=$(cd "$(dirname "$0")/.." && pwd)

# --- The fakes ---

if [[ ${0##*/} == op ]]; then
  case $* in
    "item get owner/name signing --vault some vault --format json")
      echo '{"id": "item-id", "vault": {"id": "vault-id"}}'
      ;;
    "read --no-newline op://vault-id/item-id/"*) cat "$ITEM/${3##*/}" ;;
    *)
      echo "not found: $*" >&2
      exit 1
      ;;
  esac
  exit
fi

if [[ ${0##*/} == gh ]]; then
  change() {
    jq "$@" "$HUB/environment" >"$HUB/new"
    mv "$HUB/new" "$HUB/environment"
  }
  echo "$*" >>"$HUB/log"
  if [[ -f $HUB/fail && "$*" == *$(<"$HUB/fail")* ]]; then
    echo "gh: HTTP 502" >&2
    exit 1
  fi
  policies=repos/jimeh/mediabox/environments/macos-signing/deployment-branch-policies
  # The names of jq are not variables of Bash.
  # shellcheck disable=SC2016
  case $* in
    "secret set "*" --env macos-signing --repo jimeh/mediabox" | "variable set "*" --env macos-signing --repo jimeh/mediabox")
      change --arg kind "$1" --arg name "$3" --rawfile value /dev/stdin '.[$kind][$name] = $value'
      ;;
    "api --method PUT ${policies%/*} --input -") change --slurpfile settings /dev/stdin '.settings = $settings[0]' ;;
    "api $policies?per_page=100") jq '{branch_policies: .policies}' "$HUB/environment" ;;
    "api --method POST $policies --input -")
      change --slurpfile policy /dev/stdin '.next += 1 | .policies += [$policy[0] + {id: .next}]'
      ;;
    "api --method DELETE $policies/"*)
      change --argjson id "${4##*/}" '.policies |= map(select(.id != $id))'
      ;;
    *)
      echo "the fake gh does not know: $*" >&2
      exit 1
      ;;
  esac
  exit
fi

# --- Helpers ---

base=$(mktemp -d)
trap 'rm -rf "$base"' EXIT
mkdir "$base/bin"
for name in gh op; do ln -s "$root/scripts/set-up-signing_test.sh" "$base/bin/$name"; done
export PATH=$base/bin:$PATH
unset GH_REPO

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

set_up() { "$root/scripts/set-up-signing.sh" "$@"; }

# environment <filter>: prints a part of the environment.
environment() { jq --raw-output "$1" "$HUB/environment"; }
branches() { environment '.policies | map("\(.type) \(.name)") | sort | join(", ")'; }

# Begins a test with a complete item and without an environment.
begin() {
  export HUB=$work/hub ITEM=$work/item SIGNING_ITEM="op://some vault/owner/name signing"
  mkdir -p "$HUB" "$ITEM"
  : >"$HUB/log"
  : >"$work/err"
  echo '{"next": 100, "policies": []}' >"$HUB/environment"
  printf ABCDE12345 >"$ITEM/team-id"
  # shellcheck disable=SC2016 # The dollar belongs to the password.
  printf ' pass $word"' >"$ITEM/p12-password"
  # Long enough for more than one line of Base64, and with a zero byte.
  { printf 'certificate\0' && printf '%0100d' 0; } >"$ITEM/developer-id-application.p12"
  printf issuer >"$ITEM/notary-issuer-id"
  printf key-id >"$ITEM/notary-key-id"
  printf -- '-----BEGIN PRIVATE KEY-----\nprivate\n-----END PRIVATE KEY-----\n' >"$ITEM/notary-key.p8"
}

# --- The tests ---

test_it_makes_the_environment() {
  must set_up
  expect branches "$(branches)" "branch main"
  expect settings "$(environment '.settings | tojson')" \
    '{"wait_timer":0,"reviewers":null,"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}'
  expect secrets "$(environment '.secret | keys | join(" ")')" "MACOS_CERTIFICATE MACOS_CERTIFICATE_PASSWORD NOTARY_KEY"
  expect variables "$(environment '.variable | tojson')" \
    '{"NOTARY_KEY_ID":"key-id","NOTARY_ISSUER_ID":"issuer","APPLE_TEAM_ID":"ABCDE12345"}'
  must cmp <(environment .secret.MACOS_CERTIFICATE | base64 --decode) "$ITEM/developer-id-application.p12"
  expect "the lines of the certificate" "$(environment '.secret.MACOS_CERTIFICATE | contains("\n")')" false
  expect "the password" "$(environment .secret.MACOS_CERTIFICATE_PASSWORD)" "$(<"$ITEM/p12-password")"
  expect "the key" "$(environment .secret.NOTARY_KEY)" "$(<"$ITEM/notary-key.p8")"
}

test_no_secret_is_in_an_argument_or_in_the_output() {
  local secret
  must set_up
  for secret in "$(<"$ITEM/p12-password")" private "$(environment .secret.MACOS_CERTIFICATE)"; do
    if grep -qF -- "$secret" "$work/out" "$work/err" "$HUB/log"; then not_ok "found a secret: $secret"; fi
  done
}

# Otherwise every branch could use the secrets for a moment.
test_the_limit_to_branches_comes_before_the_secrets() {
  local call
  for call in "--method PUT" "policies?per_page" "--method POST"; do
    echo "$call" >"$HUB/fail"
    must_fail set_up
    expect_error "HTTP 502"
    expect secrets "$(environment .secret)" null
  done
}

test_only_main_and_the_named_branches_may_use_it() {
  must set_up topic/one main
  expect branches "$(branches)" "branch main, branch topic/one"
  # A tag with the name of a branch does not count as the branch.
  jq '.policies |= map(if .name == "main" then .type = "tag" else . end)' "$HUB/environment" >"$HUB/new"
  mv "$HUB/new" "$HUB/environment"
  printf new >"$ITEM/notary-key-id"
  must set_up
  expect branches "$(branches)" "branch main"
  expect "the variable" "$(environment .variable.NOTARY_KEY_ID)" new
  # Again, with nothing to change.
  : >"$HUB/log"
  must set_up
  expect "changes of branches" "$(grep -cE 'POST|DELETE' "$HUB/log" || true)" 0
}

test_a_wrong_item_changes_nothing() {
  local file
  for file in "$ITEM"/*; do
    mv "$file" "$work/saved"
    must_fail set_up
    expect_error "The field ${file##*/} of the item cannot be read. Nothing was changed on GitHub."
    : >"$file"
    must_fail set_up
    expect_error "Nothing was changed on GitHub."
    mv "$work/saved" "$file"
  done
  SIGNING_ITEM="op://some vault/other" must_fail set_up
  expect_error "There is no item other in the vault some vault"
  SIGNING_ITEM="" must_fail set_up
  expect_error "SIGNING_ITEM has to name an item"
  must_fail set_up 'release/*'
  expect_error "not a branch: release/*"
  expect "what gh was asked" "$(<"$HUB/log")" ""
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
