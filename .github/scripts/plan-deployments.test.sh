#!/usr/bin/env bash
# Self-test of plan-deployments.sh: planted duplicates and malformed values
# must fail it (before any cf auth in deploy.yml), a valid matrix must pass.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$here/plan-deployments.sh"
fails=0

export BACKEND_HOST=app-a SAP_DESTINATION=DEST_A SAP_CLIENT="" XSUAA_REQUIRED_SCOPE=""

leg() { # leg name host dest client scope (jq escapes quotes and the like)
  jq -n -c --arg n "$1" --arg h "$2" --arg d "$3" --arg c "$4" --arg s "$5" \
    '{name:$n, backend_host:$h, sap_destination:$d, sap_client:$c, xsuaa_required_scope:$s}'
}

expect() { # expect <pass|fail> <description> <EXTRA_DEPLOYMENTS value> [expected message fragment]
  local want=$1 desc=$2 extra=$3 frag=${4:-} out rc
  out=$(EXTRA_DEPLOYMENTS="$extra" bash "$script" 2>&1)
  rc=$?
  if [ "$want" = pass ] && [ "$rc" -ne 0 ]; then
    echo "FAIL: $desc: wanted success, got rc=$rc: $out"; fails=$((fails + 1)); return
  fi
  if [ "$want" = fail ]; then
    if [ "$rc" -eq 0 ]; then echo "FAIL: $desc: wanted failure, passed"; fails=$((fails + 1)); return; fi
    if [ -n "$frag" ] && ! grep -qF -- "$frag" <<<"$out"; then
      echo "FAIL: $desc: failed, but the message lacks '$frag': $out"; fails=$((fails + 1)); return
    fi
  fi
  echo "ok: $desc"
}

expect pass "only the default leg" ""
expect pass "a second distinct leg" "[$(leg prod app-b DEST_B 100 'app!t1.User')]"
expect pass "client empty or three digits" "[$(leg prod app-b DEST_B 010 '')]"

expect fail "duplicate app name across legs" "[$(leg prod app-a DEST_B 100 '')]" "share the same app name"
expect fail "duplicate destination across legs" "[$(leg prod app-b DEST_A 100 '')]" "share the same SAP destination"
expect fail "duplicate leg name" "[$(leg default app-b DEST_B 100 '')]" "share the same leg name"
expect fail "an app that is another leg's approuter" "[$(leg prod app-a-web DEST_B 100 '')]" "approuter"
expect fail "invalid client (letters)" "[$(leg prod app-b DEST_B 1x0 '')]" "three digits"
expect fail "invalid client (two digits)" "[$(leg prod app-b DEST_B 10 '')]" "three digits"
expect fail "empty destination" "[$(leg prod app-b '' 100 '')]" "sap_destination"
expect fail "destination with a quote" "[$(leg prod app-b 'DE"ST' 100 '')]" "sap_destination"
expect fail "scope with whitespace" "[$(leg prod app-b DEST_B 100 'a b')]" "xsuaa_required_scope"
expect fail "invalid host name" "[$(leg prod 'App_B' DEST_B 100 '')]" "not a valid CF host name"
expect fail "destination equal up to case" "[$(leg prod app-b dest_a 100 '')]" "share the same SAP destination"
expect fail "trailing newline in the host" "[$(leg prod $'app-b\n' DEST_B 100 '')]" "control characters"
expect fail "trailing newline in the client" "[$(leg prod app-b DEST_B $'100\n' '')]" "control characters"
expect fail "null value" '[{"name":"prod","backend_host":"app-b","sap_destination":null,"sap_client":"","xsuaa_required_scope":""}]' "must be a string"
expect fail "number value" '[{"name":"prod","backend_host":"app-b","sap_destination":"D","sap_client":100,"xsuaa_required_scope":""}]' "must be a string"
expect fail "an extra leg that is the default's approuter" "[$(leg prod app-a-web DEST_B 100 '')]" "approuter"
expect fail "unknown key" '[{"name":"prod","backend_host":"app-b","sap_destination":"D","sap_client":"","xsuaa_required_scope":"","extra":"x"}]' "keys must be exactly"
expect fail "not an array" '{"name":"prod"}' "JSON array"

# The default leg is validated too.
out=$(BACKEND_HOST=app-a SAP_DESTINATION="" EXTRA_DEPLOYMENTS="" bash "$script" 2>&1); rc=$?
if [ "$rc" -eq 0 ]; then echo "FAIL: empty default destination passed"; fails=$((fails + 1)); else echo "ok: empty default destination"; fi
out=$(BACKEND_HOST=app-a SAP_CLIENT=12 EXTRA_DEPLOYMENTS="" bash "$script" 2>&1); rc=$?
if [ "$rc" -eq 0 ]; then echo "FAIL: invalid default client passed"; fails=$((fails + 1)); else echo "ok: invalid default client"; fi

# The output is a JSON array with one object per leg.
n=$(EXTRA_DEPLOYMENTS="[$(leg prod app-b DEST_B 100 '')]" bash "$script" | jq 'length')
if [ "$n" != 2 ]; then echo "FAIL: expected 2 legs, got $n"; fails=$((fails + 1)); else echo "ok: two legs in the output"; fi

[ "$fails" -eq 0 ]
