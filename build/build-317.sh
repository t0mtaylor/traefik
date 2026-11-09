#!/bin/bash
# Build both custom traefik 3.7.17 images (internal tt-rc + external waf-dash).
# go.mod needs go 1.27 -> golang:1.27. webui: buildx.Dockerfile focuses --production
# (strips devDeps) but build:prod needs vitest/vite/tsc/eslint -> re-add full deps in-container.
set -uo pipefail
cd /root/traefik-fork || exit 1
VER="v3.7.17"; DATE="$(date -u +%Y-%m-%d)"
RESULT=build/.build-317.result; : > "$RESULT"
UID_GID="$(id -u):$(id -g)"
gen_webui() {
  make build-webui-image || return 1
  rm -rf webui/static 2>/dev/null; mkdir -p webui/static
  # add devDeps (focus --all, no --production) THEN build:prod (test+tsc+lint+build) in one container
  docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui \
    sh -c "yarn workspaces focus --all && yarn build:prod" || return 1
  docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui \
    chown -R "$UID_GID" ./static || true
  [ -f webui/static/index.html ] || { echo "NO index.html"; return 1; }
}
GOBUILD() {
  docker run --rm -v /root/traefik-fork:/w -v /root/.gocache-traefik:/gocache -w /w \
    -e GOOS=linux -e GOARCH=amd64 -e CGO_ENABLED=0 -e GOTOOLCHAIN=local \
    -e GOCACHE=/gocache -e GOMODCACHE=/gocache/mod golang:1.27 \
    go build -ldflags "-s -w -X github.com/traefik/traefik/v3/pkg/version.Version=${VER} -X github.com/traefik/traefik/v3/pkg/version.Codename=cheddar -X github.com/traefik/traefik/v3/pkg/version.BuildDate=${DATE}" \
    -o dist/linux/amd64/traefik ./cmd/traefik
}
build_variant() {
  local branch="$1" variant="$2"
  echo "######## $(date -u +%H:%M:%S) BUILD $variant ($branch) ########"
  git checkout "$branch" || return 1
  local sha; sha="$(git rev-parse --short HEAD)"
  local tag="localhost:5000/traefik:${VER#v}-${variant}-${sha}"
  echo "--- webui ($variant) ---"; gen_webui || { echo "WEBUI_FAIL $variant"; return 1; }
  echo "--- go binary ($variant) ---"; GOBUILD || { echo "GOBUILD_FAIL $variant"; return 1; }
  file dist/linux/amd64/traefik
  echo "--- image $tag ---"
  docker build -f Dockerfile.tt -t "$tag" . || { echo "IMGBUILD_FAIL $variant"; return 1; }
  docker push "$tag" || { echo "PUSH_FAIL $variant"; return 1; }
  local digest; digest="$(docker inspect --format='{{index .RepoDigests 0}}' "$tag" 2>/dev/null)"
  echo "OK $variant tag=$tag sha=$sha digest=$digest" | tee -a "$RESULT"
  docker run --rm --entrypoint /usr/local/bin/traefik "$tag" version 2>&1 | tr '\n' ' '; echo
}
echo "===== BUILD-317 START $(date -u) ====="
build_variant "build/waf-dash-shadow" "waf-dash" && build_variant "develop-376" "tt-rc"
rc=$?
echo "===== BUILD-317 END $(date -u) rc=$rc ====="; echo "DONE rc=$rc" >> "$RESULT"
