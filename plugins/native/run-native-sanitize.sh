#!/bin/bash
# run-native-sanitize.sh TARGET... - m1-run entrypoint (lead 2026-11-24, part of the L2 gate): the native make targets
# under AddressSanitizer + UndefinedBehaviorSanitizer (UB fatal). The m1-run workspace is REUSED between builds, and
# the targets compile objects into the tree (ppmd7/*.o, libboom_lz), so this builds in a THROWAWAY detached worktree
# of the checked-out commit, never in the job tree: no sanitized object can leak into a later plain build.
# Targets that set their own -fsanitize=thread (test-jpd-once-sanitize) cannot combine with ASan; leave them out.
# Output is streamed (the job's no-output watchdog), each target also lands in $OUT_DIR/asan-<target>.log.
# Exit = the number of failed targets (0 = all pass).
set -u -o pipefail
OUT=${OUT_DIR:?OUT_DIR unset}
HERE=$(cd "$(dirname "$0")" && pwd)
cd "$HERE/../.."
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
REV=$(git rev-parse HEAD)
WT="$(mktemp -d "${TMPDIR:-/tmp}/native-asan-XXXXXX")/wt"  # outside $OUT_DIR: that is archived
mkdir -p "$(dirname "$WT")"
wt_add "$WT" "$REV" || { echo "FAIL: worktree"; exit 1; }
trap 'wt_remove "$WT"' EXIT INT TERM
mkdir -p "$WT/plugins/native/build"
cp -R "$HERE/build/web-ppmd-dicts" "$WT/plugins/native/build/" || { echo "FAIL: no web-ppmd-dicts in $HERE/build"; exit 1; }
B=$(brew --prefix 2>/dev/null || echo /opt/homebrew)
SAN="-fsanitize=address,undefined -fno-sanitize-recover=undefined -fno-omit-frame-pointer -g"
export ASAN_OPTIONS=detect_leaks=0:abort_on_error=0 UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=1
printf 'target\trc\tseconds\n' > "$OUT/asan-summary.tsv"
fail=0
for t in "$@"; do
  case "$t" in test|test-[a-z0-9-]*) ;; *) echo "refusing target '$t'"; fail=$((fail + 1)); continue ;; esac
  # ThreadSanitizer targets build with -fsanitize=thread, which clang refuses beside address (m1-run #709); and the
  # full test-ppt-budget scores mutants, which is not meaningful under a sanitizer: use test-ppt-budget-base.
  case "$t" in test-ppt-snapshot-race|test-jpd-once-sanitize|test-ppt-budget)
    echo "refusing target '$t' here (TSan target, or mutant scoring): it belongs to the plain gate"; fail=$((fail + 1)); continue ;; esac
  t0=$SECONDS
  echo "=== asan+ubsan: make $t"
  env CPATH="$B/include" LIBRARY_PATH="$B/lib" make -C "$WT/plugins/native" "CC=cc $SAN" "CXX=c++ $SAN" "$t" 2>&1 | tee "$OUT/asan-$t.log"
  rc=$?
  # ANY sanitizer report in the target's output fails it, whatever its rc (lead 2026-12-05). Targets whose recipes
  # run deliberate-crash mutants send those runs to their own log files (test-ppt-drift-asan), never to this output;
  # #709 measured 0 report lines in every target.
  reps=$(grep -cE "ERROR: AddressSanitizer|runtime error:|ERROR: UndefinedBehaviorSanitizer" "$OUT/asan-$t.log")
  echo "sanitizer report lines in $t: $reps"
  [ "$reps" = 0 ] || { [ $rc = 0 ] && rc=98; }
  printf '%s\t%s\t%s\n' "$t" "$rc" "$((SECONDS - t0))" >> "$OUT/asan-summary.tsv"
  [ $rc = 0 ] || { echo "FAIL: $t (rc $rc)"; fail=$((fail + 1)); }
done
echo "--- asan+ubsan summary"; column -t "$OUT/asan-summary.tsv" 2>/dev/null || cat "$OUT/asan-summary.tsv"
exit $fail
