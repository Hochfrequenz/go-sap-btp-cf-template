#!/usr/bin/env bash
# Cross-compiles the static Linux/amd64 binary the binary_buildpack launches,
# to bin/server, with the build info that /version reports. The one build
# recipe for CD: deploy.yml and release-assets.yml both call it, so the
# binary a release deploys and the binary it publishes are built the same
# way (a comment asking two copies to stay in sync would not keep them so).
# `make build-linux` is the laptop equivalent.
#
# Environment:
#   TAG             the release tag; becomes `version` (default: git describe)
#   DEFAULT_BRANCH  the repository's default branch, for build-info.sh
#                   (actions/checkout leaves no origin/HEAD)
#
# CGO_ENABLED=0 avoids a C toolchain dependency on the runner and produces a
# fully static binary with no glibc version coupling.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

mkdir -p bin
MODULE=$(head -1 go.mod | awk '{print $2}')
while IFS='=' read -r key value; do
  case "$key" in
    version) VERSION=$value ;;
    commit) COMMIT=$value ;;
    branch) BRANCH=$value ;;
    build_date) BUILD_DATE=$value ;;
  esac
done < <(bash .github/scripts/build-info.sh "${TAG:-}")
echo "module=${MODULE} version=${VERSION} commit=${COMMIT} branch=${BRANCH} date=${BUILD_DATE}"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
  -ldflags "-X 'main.version=${VERSION}' -X 'main.commit=${COMMIT}' -X 'main.branch=${BRANCH}' -X 'main.buildDate=${BUILD_DATE}'" \
  -o bin/server ./cmd/server
file bin/server 2>/dev/null || true
ls -lh bin/server
