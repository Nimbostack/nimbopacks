#!/bin/sh
# Checks that `nimbopacks update --check` fails on vulnerable-app, with the real
# toolchain. Usage: check-gate.sh <nimbopacks binary>
set -eu
bin=$1
app=$(dirname "$0")/vulnerable-app
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

expect() { # <exit code> <text in the report> <command...>
  want=$1 text=$2
  shift 2
  echo "+ $*"
  code=0
  "$@" > "$out/log" 2>&1 || code=$?
  if [ "$code" -ne "$want" ] || ! grep -q "$text" "$out/log"; then
    cat "$out/log"
    echo "FAIL: exit $code, want $want and \"$text\" in the output"
    exit 1
  fi
}

# One architecture, through the build that update runs itself.
expect 1 "lodash@4.17.4" "$bin" update "$app" --check --fail-on critical

# Two architectures, from an existing build.
expect 0 "Image:" "$bin" build "$app" --arch x86_64,aarch64 -o "$out/two"
expect 1 "lodash@4.17.4.*(x86_64, aarch64)" "$bin" update "$app" --check --fail-on critical --image "$out/two/image.tar" \
  --sbom "$out/two/sbom-x86_64.spdx.json" --sbom "$out/two/sbom-aarch64.spdx.json"

# The SBOM alone misses it. If this starts to fail, apko lists application
# libraries and ADR-0007 can be simplified.
expect 0 "libraries inside the application are not scanned" "$bin" update "$app" --check --fail-on critical --sbom "$out/two/sbom-x86_64.spdx.json"
echo "PASS"
