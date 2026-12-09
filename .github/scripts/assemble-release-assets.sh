#!/usr/bin/env bash
# Collects the release assets into a directory: the binary built by
# build-binary.sh (bin/server, shipped as `server`), the manifest, the
# XSUAA descriptor and the example vars, plus SHA256SUMS over those four.
# Usage: assemble-release-assets.sh <output dir>
set -euo pipefail
out=${1:?usage: assemble-release-assets.sh <output dir>}
cd "$(git rev-parse --show-toplevel)"

for f in bin/server manifest.yml xs-security.json vars.example.yml; do
  [ -f "$f" ] || { echo "::error::$f is missing; build the binary first (build-binary.sh)"; exit 1; }
done

rm -rf "$out"
mkdir -p "$out"
cp bin/server "$out/server"
cp manifest.yml xs-security.json vars.example.yml "$out/"
(cd "$out" && sha256sum server manifest.yml xs-security.json vars.example.yml >SHA256SUMS)
# The checksums must verify against the files as they will be uploaded.
(cd "$out" && sha256sum -c SHA256SUMS)
ls -l "$out"
