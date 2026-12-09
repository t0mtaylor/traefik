#!/bin/bash
# Build the BOOM-native INT traefik image (localhost:5000/traefik:3.7.20-tt-<sha>-native) HERMETICALLY.
# libboom_lz.so is compiled from vendored source (plugins/native @HEAD) INSIDE Dockerfile.ttnative
# stage 1 — no prebuilt .so. This is the committed, repeatable replacement for the ad-hoc/isolated-
# worktree build whose drift off HEAD caused the 2026-12-09 stale-.so incident.
#
# ====================================================================================================
# DO NOT RUN until BOTH gates clear:
#   (1) the owner OKs the build HOST — mx01-bounded window vs a wired M1 fork lane (lead escalated).
#   (2) boom_build has cleared the Collector delta.  [DONE 2026-12-09 — Gate-1 re-signed-off]
# Guardrails (lead, 2026-12-09): inject:false holds to the canary's last step; no EXT change; canary
# ONE router via `docker service update` (image-first), NEVER a bare `docker stack deploy` (it strips
# the ttdf-valkey overlay + WAF_VALKEY_* env -> degraded 0B); rollback image pinned.
# ====================================================================================================
#
# This script is BOUNDED for an mx01 window (mx RSS/swap history): memory/swap preflight that ABORTS a
# tight host, nice/ionice on every heavy step, and it leaves NOTHING running. On an arm64 host (M1)
# run with BUILDX=1 so the image is cross-built linux/amd64.
set -uo pipefail
cd /root/traefik-fork || exit 1
export DOCKER_BUILDKIT=1
VER="v3.7.20"; BDATE="$(date -u +%Y-%m-%d)"
SHA="$(git rev-parse --short HEAD)"
TAG="localhost:5000/traefik:${VER#v}-tt-${SHA}-native"
RESULT="build/.build-native-3720.result"; : > "$RESULT"
log(){ echo "$@" | tee -a "$RESULT"; }
log "===== BUILD-NATIVE START $(date -u) tag=$TAG sha=$SHA ====="

# --- bounded-host preflight: abort if this host is under memory/swap pressure (mx RSS/swap history) ---
AVAIL_MB=$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)
SWAP_USED_MB=$(free -m | awk '/Swap:/{print $3}')
log "preflight: MemAvailable=${AVAIL_MB}MB SwapUsed=${SWAP_USED_MB}MB host=$(hostname)"
if [ "${AVAIL_MB:-0}" -lt 3072 ];    then log "ABORT: MemAvailable <3GB — not safe to build here"; exit 1; fi
if [ "${SWAP_USED_MB:-0}" -gt 1024 ]; then log "ABORT: >1GB swap in use — host under pressure"; exit 1; fi

# --- webui (traefik go:embeds webui/static at compile time; it must exist in the build context) ---
log "--- webui ---"
make build-webui-image || { log "WEBUI_IMG_FAIL"; exit 1; }
rm -rf webui/static; mkdir -p webui/static
nice -n 15 ionice -c3 docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui \
  sh -c "yarn workspaces focus --all && yarn build:prod" || { log "WEBUI_BUILD_FAIL"; exit 1; }
docker run --rm -v "$PWD/webui/static":/src/webui/static traefik-webui chown -R "$(id -u):$(id -g)" ./static || true
[ -f webui/static/index.html ] || { log "NO_WEBUI_INDEX"; exit 1; }

# --- hermetic image build: Dockerfile.ttnative does native .so (stage 1, FFI==13900 + LDD_CHECK),
#     CGO go build -tags boom_native (stage 2), assemble on alpine 3.23 (stage 3). nice/ionice-bounded. ---
log "--- image (hermetic) ---"
BUILD=(docker build)
[ "${BUILDX:-0}" = "1" ] && BUILD=(docker buildx build --platform linux/amd64 --load)
nice -n 15 ionice -c3 "${BUILD[@]}" -f Dockerfile.ttnative \
  --build-arg VER="$VER" --build-arg SHA="$SHA" --build-arg BDATE="$BDATE" \
  -t "$TAG" . || { log "IMGBUILD_FAIL"; exit 1; }

# --- push to the local registry + prove the binary + its native FFI are live ---
docker push "$TAG" || { log "PUSH_FAIL"; exit 1; }
DIGEST="$(docker inspect --format='{{index .RepoDigests 0}}' "$TAG" 2>/dev/null)"
docker run --rm --entrypoint /usr/local/bin/traefik "$TAG" version 2>&1 | tr '\n' ' '; echo
# Runtime NEEDED proof: the deployed .so must resolve with only libc(.musl) [+ libstdc++ per DECISION c].
docker run --rm --entrypoint /bin/sh "$TAG" -c 'ldd /usr/lib/libboom_lz.so 2>&1 | grep -iE "not found|error" && echo SO_UNRESOLVED || echo SO_OK'
log "OK tag=$TAG sha=$SHA digest=$DIGEST"

# --- leave nothing running (fleet hard rule: no lingering processes/containers/captures) ---
docker ps --filter ancestor=traefik-webui -q | xargs -r docker rm -f >/dev/null 2>&1 || true
log "===== BUILD-NATIVE END $(date -u) ====="; log "DONE"
# After this: hand boom_build the exact TAG for Gate-2 (incl the >16MiB over-cap passthrough case),
# then one-router canary (inject:false byte-baseline first), then PAUSE for lead+owner rollout confirm.
