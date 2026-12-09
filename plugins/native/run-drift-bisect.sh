#!/bin/sh
# run-drift-bisect.sh REF... - m1-run entrypoint (lead 2026-11-24): build plugins/native/test_ppt_drift.cpp (from THIS
# tree) against the 0x28 headers of each REF (a detached worktree) and run it, to find WHEN the CM drift started:
# e.g. the shipped tip 05632c55 (ffi 13700), abd59978^ (39756710) and abd59978 (macOS COW views via an unlinked temp
# file). The dict registry JSON comes from THIS tree (old REFs have none; it only sizes the budget, lifted here).
# Each REF's result lands in $OUT_DIR/drift-<ref>.log; a summary line per REF at the end. Exit 0 always (a report).
set -u
export DRIFT_ROUNDS="${DRIFT_ROUNDS:-40}"  # encode rounds per file and restore mode (#649: ~1 in 10 drift at L2)
OUT=${OUT_DIR:?OUT_DIR unset}
HERE=$(cd "$(dirname "$0")" && pwd)
cd "$HERE/../.."
node scripts/ensure-web-ppmd-dicts.mjs > "$OUT/dicts.log" 2>&1 || echo "dicts: see $OUT/dicts.log"
# Worktrees go through ci/jenkins/bin/safe-worktree.sh when this REF has it (df floor + registered remove); until it
# lands, the same rule inline: refuse below BOOM_WORKTREE_MIN_FREE_GB (default 20) GiB free, remove on EXIT.
wt_add() {
  if [ -x ci/jenkins/bin/safe-worktree.sh ]; then ci/jenkins/bin/safe-worktree.sh add "$1" "$2"; return $?; fi
  local free; free=$(df -Pk "$(dirname "$1")" | awk 'NR==2 {print int($4 / 1048576)}')
  [ "${free:-0}" -ge "${BOOM_WORKTREE_MIN_FREE_GB:-20}" ] || { echo "worktree REFUSED $1: ${free} GiB free" >&2; return 3; }
  git worktree add -q --detach "$1" "$2"
}
wt_remove() {
  if [ -x ci/jenkins/bin/safe-worktree.sh ]; then ci/jenkins/bin/safe-worktree.sh remove "$1"; else git worktree remove --force "$1"; fi
}
SUMMARY=""
WT=""
trap '[ -n "$WT" ] && wt_remove "$WT"' EXIT INT TERM
for REF in "$@"; do
  case "$REF" in *[!A-Za-z0-9._/-]*|"") echo "bad REF"; continue ;; esac
  WT="$(mktemp -d "${TMPDIR:-/tmp}/drift-XXXXXX")/wt"  # outside $OUT_DIR: that is archived
  mkdir -p "$(dirname "$WT")"
  wt_add "$WT" "$REF" || { SUMMARY="$SUMMARY
$REF: worktree FAILED"; continue; }
  cp "$HERE/test_ppt_drift.cpp" "$WT/plugins/native/test_ppt_drift.cpp"
  mkdir -p "$WT/plugins/native/build"
  cp -R "$HERE/build/web-ppmd-dicts" "$WT/plugins/native/build/" 2>/dev/null || true
  ( cd "$WT/plugins/native" &&
    for c in ppmd7/Ppmd7.c ppmd7/Ppmd7Dec.c ppmd7/Ppmd7Enc.c ppmd7/boom_ppmd7.c ppmd7-dict/boom_ppmd7_dict.c ppmd7-dict/boom_ppmd7_snapshot.c; do
      cc -O2 -I. -Ippmd7 -I../cpp/include -c "$c" -o "build/$(basename "$c" .c).o" || exit 1
    done &&
    c++ -std=c++17 -O2 -I. -Ippmd7 -I../cpp/include -o build/test_ppt_drift test_ppt_drift.cpp build/Ppmd7.o build/Ppmd7Dec.o build/Ppmd7Enc.o build/boom_ppmd7.o build/boom_ppmd7_dict.o build/boom_ppmd7_snapshot.o &&
    echo "--- default restore (views where the REF has them)" &&
    env -u BOOM_PRIMED_MODEL_BUDGET_MIB "$HERE/run-limit.sh" 3600 ./build/test_ppt_drift testdata/ppt_vectors.txt "$HERE/../../src/primed-ppmd-text-dict-registry.json"
    echo "--- BOOM_CM_SNAPSHOT_RESTORE=memcpy (no views)"
    env -u BOOM_PRIMED_MODEL_BUDGET_MIB BOOM_CM_SNAPSHOT_RESTORE=memcpy "$HERE/run-limit.sh" 3600 ./build/test_ppt_drift testdata/ppt_vectors.txt "$HERE/../../src/primed-ppmd-text-dict-registry.json"
  ) > "$OUT/drift-$REF.log" 2>&1
  RES=$(grep -E "^drift:|^PASS|^FAIL" "$OUT/drift-$REF.log" | tr '\n' ' ')
  [ -n "$RES" ] || RES="build or run FAILED (see drift-$REF.log): $(tail -3 "$OUT/drift-$REF.log" | tr '\n' ' ')"
  SUMMARY="$SUMMARY
$REF: $RES"
  wt_remove "$WT"; WT=""
done
echo "=== drift bisect$SUMMARY"
exit 0
