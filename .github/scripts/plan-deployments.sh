#!/usr/bin/env bash
# Plan and validate the deployments one release pushes (deploy.yml's `plan`
# job): the "default" leg from the workflow's own env, plus any further legs
# from the repository variable EXTRA_DEPLOYMENTS. Prints the legs as one
# compact JSON array on stdout and, when GITHUB_OUTPUT is set, as
# `deployments=<json>` there. Exits 1, naming every problem, before any
# `cf auth` can run.
#
# Input, all through the environment (never through ${{ }} inside a script):
#   BACKEND_HOST, SAP_DESTINATION, SAP_CLIENT, XSUAA_REQUIRED_SCOPE
#                     the default leg
#   EXTRA_DEPLOYMENTS optional JSON array of further legs, each an object with
#                     exactly the keys name, backend_host, sap_destination,
#                     sap_client, xsuaa_required_scope (the last two may be
#                     ""). Plain values, not secrets.
#
# Checks, per leg and ACROSS legs. Across legs is the point: two legs with
# the same app name overwrite one app, and two legs with the same
# destination compare a system with itself; neither gives an error anywhere
# else.
set -euo pipefail

command -v jq >/dev/null || { echo "::error::jq is required"; exit 1; }

default_leg=$(jq -n -c \
  --arg host "${BACKEND_HOST:-}" --arg dest "${SAP_DESTINATION:-}" \
  --arg client "${SAP_CLIENT:-}" --arg scope "${XSUAA_REQUIRED_SCOPE:-}" \
  '{name:"default", backend_host:$host, sap_destination:$dest, sap_client:$client, xsuaa_required_scope:$scope}')

extra="${EXTRA_DEPLOYMENTS:-}"
[ -n "$extra" ] || extra='[]'
if ! jq -e 'type == "array" and all(.[]; type == "object")' >/dev/null 2>&1 <<<"$extra"; then
  echo "::error::EXTRA_DEPLOYMENTS must be a JSON array of objects"
  exit 1
fi

legs=$(jq -c --argjson d "$default_leg" '[$d] + .' <<<"$extra")

errors=()
err() { errors+=("$1"); }

# Shape of every leg. jq prints one problem per line.
while IFS= read -r line; do
  if [ -n "$line" ]; then err "$line"; fi
done < <(jq -r '
  def keys_ok: (keys | sort) == (["backend_host","name","sap_client","sap_destination","xsuaa_required_scope"]);
  .[] | . as $l
  | (if (keys_ok | not) then "leg \(.name // "?"): keys must be exactly name, backend_host, sap_destination, sap_client, xsuaa_required_scope" else empty end),
    (if ([.[]] | all(type == "string") | not) then "leg \(.name // "?"): every value must be a string" else empty end),
    (if ([.[] | strings | select(test("[[:cntrl:]]"))] | length > 0) then "leg \(.name // "?"): values must not contain control characters (newline, tab, ...)" else empty end)
' <<<"$legs")
if [ "${#errors[@]}" -gt 0 ]; then
  printf '::error::%s\n' "${errors[@]}"
  exit 1
fi

n=$(jq 'length' <<<"$legs")
for ((i = 0; i < n; i++)); do
  get() { jq -r ".[$i].$1" <<<"$legs"; }
  name=$(get name) host=$(get backend_host) dest=$(get sap_destination)
  client=$(get sap_client) scope=$(get xsuaa_required_scope)

  [[ "$name" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$ ]] || err "leg '$name': name must be lowercase letters, digits and hyphens"
  [[ "$host" =~ ^[a-z0-9]([a-z0-9-]*[a-z0-9])?$ ]] || err "leg '$name': backend_host '$host' is not a valid CF host name (lowercase letters, digits, hyphens)"
  case "$dest" in
    "" | *[[:space:]\"\\\$]*) err "leg '$name': sap_destination must be non-empty without whitespace, quote, backslash or dollar sign" ;;
  esac
  case "$client" in
    "" | [0-9][0-9][0-9]) ;;
    *) err "leg '$name': sap_client must be empty or exactly three digits, got '$client'" ;;
  esac
  case "$scope" in
    *[[:space:]\"\\\$]*) err "leg '$name': xsuaa_required_scope must be empty or one scope without whitespace, quote, backslash or dollar sign" ;;
  esac
done

# Across legs. Every leg deploys an app named backend_host and an approuter
# named backend_host-web, so those are what must not collide.
dup() { # dup <label> <jq expression yielding one value per leg>
  local d
  d=$(jq -r "[.[] | $2] | group_by(.) | map(select(length > 1) | .[0]) | .[]" <<<"$legs")
  while IFS= read -r v; do
    if [ -n "$v" ]; then err "two legs share the same $1 '$v'"; fi
  done <<<"$d"
}
dup "leg name" ".name"
dup "app name (backend_host)" ".backend_host"
dup "SAP destination (compared case-insensitively)" ".sap_destination | ascii_downcase"
overlap=$(jq -r '[.[].backend_host] as $h | [.[].backend_host + "-web"] as $w | [$h[] | select(. as $x | $w | index($x))] | unique | .[]' <<<"$legs")
while IFS= read -r v; do
  if [ -n "$v" ]; then err "app name '$v' is also the approuter name (<backend_host>-web) of another leg"; fi
done <<<"$overlap"

if [ "${#errors[@]}" -gt 0 ]; then
  printf '::error::%s\n' "${errors[@]}"
  exit 1
fi

echo "$legs"
if [ -n "${GITHUB_OUTPUT:-}" ]; then
  echo "deployments=$legs" >>"$GITHUB_OUTPUT"
fi
