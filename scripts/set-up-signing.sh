#!/usr/bin/env bash
# set-up-signing.sh [branch...]: creates or updates the environment macos-signing on GitHub
# from an item in 1Password. Afterwards, only main and the named branches may use it.
#
#   SIGNING_ITEM   the item, such as op://vault/item. "Sign the macOS programs" in
#                  docs/build.md lists its fields
#   GH_REPO        the repository, by default jimeh/mediabox
#
# Needs op and gh, with an account that manages the repository. Only a person runs this. No
# value is ever in an argument or in the output, because others can see these.
set -euo pipefail

for branch in "$@"; do
  if ! git check-ref-format --branch "$branch" >/dev/null 2>&1; then
    echo "usage: scripts/set-up-signing.sh [branch...], and this is not a branch: $branch" >&2
    exit 2
  fi
done
if [[ ! ${SIGNING_ITEM:-} =~ ^op://([^/]+)/(.+)$ ]]; then
  echo "SIGNING_ITEM has to name an item in 1Password, such as op://vault/item." >&2
  exit 2
fi
vault=${BASH_REMATCH[1]}
title=${BASH_REMATCH[2]}
export GH_REPO=${GH_REPO:-jimeh/mediabox}

fail() {
  echo "$* Nothing was changed on GitHub." >&2
  exit 1
}

# --- Read everything first, so that a wrong item changes nothing ---

# op read refuses names with a slash and some other characters, but takes every ID.
item=$(op item get "$title" --vault "$vault" --format json |
  jq --raw-output '"op://\(.vault.id)/\(.id)"') || fail "There is no item $title in the vault $vault."
field() { op read --no-newline "$item/$1" || fail "The field $1 of the item cannot be read."; }

team_id=$(field team-id)
certificate_password=$(field p12-password)
certificate=$(field developer-id-application.p12 | base64 | tr -d '\n')
notary_issuer_id=$(field notary-issuer-id)
notary_key_id=$(field notary-key-id)
notary_key=$(field notary-key.p8)

if [[ ! $team_id =~ ^[A-Z0-9]{10}$ ]]; then fail "The field team-id does not have ten capital letters and digits."; fi
if [[ $notary_key != "-----BEGIN PRIVATE KEY-----"* ]]; then fail "The file notary-key.p8 is not a private key."; fi
if [[ ! $certificate_password || ! $certificate || ! $notary_issuer_id || ! $notary_key_id ]]; then
  fail "A field of the item is empty."
fi

# --- The environment ---

readonly name=macos-signing
readonly environment=repos/$GH_REPO/environments/$name
echo "The environment $name of $GH_REPO:"

# The limit to some branches comes before the secrets.
gh api --method PUT "$environment" --input - >/dev/null <<'JSON'
{
  "wait_timer": 0,
  "reviewers": null,
  "deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}
}
JSON
policies=$(gh api "$environment/deployment-branch-policies?per_page=100")
changes=$(jq --raw-output '
  .branch_policies as $old
  | ($ARGS.positional | unique) as $new
  | ($old[] | select(.type != "branch" or (.name | IN($new[]) | not)) | "remove \(.id) \(.name)"),
    ($new - [$old[] | select(.type == "branch") | .name] | .[] | "add - \(.)")
' --args main "$@" <<<"$policies")
while read -r change id branch; do
  case $change in
    remove)
      gh api --method DELETE "$environment/deployment-branch-policies/$id"
      echo "  $branch may not use it any more"
      ;;
    add)
      jq --null-input --arg name "$branch" '{$name, type: "branch"}' |
        gh api --method POST "$environment/deployment-branch-policies" --input - >/dev/null
      echo "  $branch may use it"
      ;;
  esac
done <<<"$changes"

# set_value <secret|variable> <name> <value>
set_value() {
  printf %s "$3" | gh "$1" set "$2" --env "$name" --repo "$GH_REPO"
  echo "  has the $1 $2"
}
set_value secret MACOS_CERTIFICATE "$certificate"
set_value secret MACOS_CERTIFICATE_PASSWORD "$certificate_password"
set_value secret NOTARY_KEY "$notary_key"
set_value variable NOTARY_KEY_ID "$notary_key_id"
set_value variable NOTARY_ISSUER_ID "$notary_issuer_id"
set_value variable APPLE_TEAM_ID "$team_id"
