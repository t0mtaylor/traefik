#!/bin/bash
# Build the SINGLE superset external traefik 3.7.17 image (one image for both ext+int;
# WAF/features inert unless configured). Neutral tag (not -waf-dash-). go.mod needs go 1.27.
set -uo pipefail
cd /root/traefik-fork || exit 1
VER="v3.7.17"; DATE="$(date -u +%Y-%m-%d)"; UID_GID="$(id -u):$(id -g)"
RESULT=build/.build-single.result; : > "$RESULT"
git checkout build/waf-dash-shadow 2>&1 | tail -1
SHA="$(git rev-parse --short HEAD)"
TAG="localhost:5000/traefik:${VER#v}-tt-${SHA}"
echo "===== BUILD-SINGLE START $(date -u) tag=$TAG ====="
echo "--- webui ---"
make build-webui-image || { echo "WEBUI_IMG_FAIL" | tee -a "$RESULT"; exit 1; }
rm -rf webui/static 2>/dev/null; mkdir -p webui/static
docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui \
  sh -c "yarn workspaces focus --all && yarn build:prod" || { echo "WEBUI_BUILD_FAIL" | tee -a "$RESULT"; exit 1; }
docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui chown -R "$UID_GID" ./static || true
[ -f webui/static/index.html ] || { echo "NO_INDEX" | tee -a "$RESULT"; exit 1; }
echo "--- go binary ---"
docker run --rm -v /root/traefik-fork:/w -v /root/.gocache-traefik:/gocache -w /w \
  -e GOOS=linux -e GOARCH=amd64 -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
  -e GOCACHE=/gocache -e GOMODCACHE=/gocache/mod golang:1.27 \
  go build -ldflags "-s -w -X github.com/traefik/traefik/v3/pkg/version.Version=${VER} -X github.com/traefik/traefik/v3/pkg/version.Codename=cheddar -X github.com/traefik/traefik/v3/pkg/version.BuildDate=${DATE} -X github.com/traefik/traefik/v3/pkg/version.Build=${SHA}" \
  -o dist/linux/amd64/traefik ./cmd/traefik || { echo "GOBUILD_FAIL" | tee -a "$RESULT"; exit 1; }
file dist/linux/amd64/traefik
echo "--- image + push ---"
docker build -f Dockerfile.tt -t "$TAG" . || { echo "IMGBUILD_FAIL" | tee -a "$RESULT"; exit 1; }
docker push "$TAG" || { echo "PUSH_FAIL" | tee -a "$RESULT"; exit 1; }
DIGEST="$(docker inspect --format='{{index .RepoDigests 0}}' "$TAG" 2>/dev/null)"
echo "OK tag=$TAG sha=$SHA digest=$DIGEST" | tee -a "$RESULT"
docker run --rm --entrypoint /usr/local/bin/traefik "$TAG" version 2>&1 | tr '\n' ' '; echo
echo "===== BUILD-SINGLE END $(date -u) =====" ; echo "DONE" >> "$RESULT"
