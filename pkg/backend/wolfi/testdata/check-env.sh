#!/bin/sh
# Checks with the real toolchain that a build cannot read nimbopacks'
# environment. Usage: check-env.sh <nimbopacks binary>
set -eu
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
code=0
NIMBOPACKS_CANARY=canary CI_CANARY=canary "$1" build "$(dirname "$0")/env-probe" -o "$out/image" > "$out/log" 2>&1 || code=$?
if [ "$code" -ne 0 ] || ! grep -q "PROBE: clean" "$out/log"; then
  grep "PROBE:\|^Error" "$out/log" || tail -20 "$out/log"
  echo "FAIL: exit $code"
  exit 1
fi
echo "PASS"
