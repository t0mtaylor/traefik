#!/bin/bash
# Build the BOOM-native INT traefik image (localhost:5000/traefik:3.7.20-tt-<sha>-native) HERMETICALLY.
# Everything happens inside Dockerfile.ttnative (webui -> native .so from vendored source -> CGO go
# build -> runtime assemble). This is the committed, reproducible replacement for the ad-hoc/isolated-
# worktree build whose drift off HEAD caused the 2026-12-09 stale-.so incident.
#
# ====================================================================================================
# HOST: BOUNDED mx01, NATIVE amd64 (owner-authorized 2026-12-09). Plain `docker build` — no buildx/QEMU
# (mx01 is amd64, so it emits linux/amd64 directly). Wiring an M1 fork Jenkins job is a later follow-up.
# GATES (both cleared 2026-12-09): boom_build Gate-1 signoff on the Collector delta + owner host OK.
# BUILD GUARDRAILS (lead): foreground, nice/ionice, headroom pre-check that ABORTS a pressured host,
# leave NOTHING behind (prune build containers + dangling intermediates, keep only the tagged result).
# POST-BUILD GUARDRAILS: inject:false holds to the canary's last step; no EXT; one-router canary via
# `docker service update` (image-first), NEVER a bare `docker stack deploy`; rollback image pinned.
# ====================================================================================================
set -uo pipefail
cd /root/traefik-fork || exit 1
export DOCKER_BUILDKIT=1
VER="v3.7.20"; BDATE="$(date -u +%Y-%m-%d)"
SHA="$(git rev-parse --short HEAD)"
TAG="localhost:5000/traefik:${VER#v}-tt-${SHA}-native"
RESULT="build/.build-native-3720.result"; : > "$RESULT"
log(){ echo "$@" | tee -a "$RESULT"; }
log "===== BUILD-NATIVE START $(date -u) host=$(hostname) tag=$TAG sha=$SHA ====="

# --- bounded-host preflight (boom_build's TREND-based gate, 2026-12-09) ---
# mx managers carry a benign ~3GB valkey/ollama/vmstorage/memcached cold-swap BASELINE, so an absolute
# "swap>1GB -> ABORT" false-aborts a buildable host. The real signals are MemAvailable + swap TREND +
# D-procs + disk, not the static swap figure. One-shot, NO retry loop (mx swap ~never drops <1GB).
swap_used(){ awk '/SwapTotal/{st=$2}/SwapFree/{sf=$2}END{print int((st-sf)/1024)}' /proc/meminfo; }
AVAIL_MB=$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)
DPROCS=$(ps -eo stat= | grep -c '^D')
DISK_FREE_GB=$(df -BG --output=avail / | awk 'NR==2{gsub(/G/,"");print $1}')
if [ "${AVAIL_MB:-0}" -lt 3072 ];  then log "ABORT: MemAvailable ${AVAIL_MB}MB <3GB (OOM risk)"; exit 2; fi
if [ "${DISK_FREE_GB:-0}" -lt 8 ]; then log "ABORT: / free ${DISK_FREE_GB}GB <8GB (build needs headroom)"; exit 2; fi
SWAP0=$(swap_used); sleep 30; SWAP1=$(swap_used); DELTA=$(( SWAP1 - SWAP0 ))
log "preflight: MemAvailable=${AVAIL_MB}MB SwapUsed ${SWAP0}->${SWAP1}MB (d${DELTA}MB/30s) Dprocs=${DPROCS} diskfree=${DISK_FREE_GB}GB load=$(awk '{print $1}' /proc/loadavg) host=$(hostname)"
if [ "$DELTA" -gt 200 ];     then log "ABORT: swap climbing +${DELTA}MB/30s — active pressure"; exit 2; fi
if [ "${DPROCS:-0}" -gt 3 ]; then log "ABORT: ${DPROCS} procs in D (IO stall)"; exit 2; fi
if [ "${SWAP0:-0}" -gt 6144 ] && [ "${AVAIL_MB:-0}" -lt 4096 ]; then log "ABORT: swap ${SWAP0}MB high + MemAvailable ${AVAIL_MB}MB marginal"; exit 2; fi
log "preflight OK: baseline-high-but-stable swap acceptable with nice/ionice"

# --- bounded SAFE docker reclaim (boom_build 2026-12-09): / is ~93% (24G free of 320G), docker on the
#     root fs; reclaim build cache (~4.2G) + dangling <none> layers to open mid-build margin.
#     CRITICAL HARD RULE (lead): NEVER `docker image prune -a` / `docker system prune -a` — those evict
#     TAGGED-but-unused images, which include the LIVE ext/int traefik images AND the rollback-pinned
#     image the one-router canary depends on (86G of tagged-unused here is intentionally NOT touched;
#     a targeted `docker rmi <old-tag>` cleanup off a preserve-list is a separate hygiene follow-up). ---
log "--- bounded reclaim (no -a) ---"
nice -n 15 ionice -c3 docker builder prune -f 2>&1 | tail -2 | tee -a "$RESULT"
nice -n 15 ionice -c3 docker image prune -f   2>&1 | tail -2 | tee -a "$RESULT"
FREE_GB=$(df -BG --output=avail /var/lib/docker | awk 'NR==2{gsub(/G/,"");print $1}')
log "disk after reclaim: ${FREE_GB}G free on docker fs"
[ "${FREE_GB:-0}" -lt 8 ] && { log "ABORT: ${FREE_GB}G free <8G — not safe to build"; exit 2; }

# --- the committed prebuilt .so must be ABSENT so stage-2's fresh compile from vendored source is
#     authoritative (belt-and-braces: it is also gitignored + not tracked) ---
rm -f plugins/native/libboom_lz.so

# --- hermetic image build: Dockerfile.ttnative stages = webui (vite) / native (make self-contained +
#     FFI==13900 + LDD_CHECK) / gobuild (CGO -tags boom_native) / runtime. nice/ionice-bounded, foreground. ---
log "--- image (hermetic, native amd64) ---"
nice -n 15 ionice -c3 docker build -f Dockerfile.ttnative \
  --build-arg VER="$VER" --build-arg SHA="$SHA" --build-arg BDATE="$BDATE" \
  -t "$TAG" . 2>&1 | tee -a "$RESULT"
rc=${PIPESTATUS[0]}
[ "$rc" -eq 0 ] || { log "IMGBUILD_FAIL rc=$rc"; exit 1; }

# --- push to the local registry + prove the binary + the deployed .so resolve ---
docker push "$TAG" || { log "PUSH_FAIL"; exit 1; }
DIGEST="$(docker inspect --format='{{index .RepoDigests 0}}' "$TAG" 2>/dev/null)"
docker run --rm --entrypoint /usr/local/bin/traefik "$TAG" version 2>&1 | tr '\n' ' '; echo
docker run --rm --entrypoint /bin/sh "$TAG" -c 'ldd /usr/lib/libboom_lz.so 2>&1 | grep -iqE "not found|error" && echo SO_UNRESOLVED || echo SO_OK'
log "OK tag=$TAG sha=$SHA digest=$DIGEST"

# --- leave nothing behind (fleet hard rule): prune dangling intermediates this build created ---
docker image prune -f >/dev/null 2>&1 || true
log "===== BUILD-NATIVE END $(date -u) ====="; log "DONE"
# Next: hand boom_build the exact TAG for Gate-2 (matrix no-gap + no-double-encode 65536/65537/4MB +
# >64KB no-hang + byte-baseline oracle + FFI 13900 + >16MiB over-cap memory-bounded case), then the
# one-router canary (inject:false byte-baseline first), then PAUSE for the owner's rollout confirmation.
