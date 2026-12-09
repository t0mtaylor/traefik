#!/bin/sh
# m1-run entrypoint: test_ppt_budget under AddressSanitizer, stdout LINE-BUFFERED, so a crash is attributed
# to the exact block that ran last (m1-run #406: stdout to a file is fully buffered, so the last printed
# line - the hostile-growth block - was 4 KiB of output BEHIND the crash).
#   1. the test as of 3b4b13d9 (the #406 crash) -> expected: ASan SEGV report + the block it died in;
#   2. the test at HEAD (max-models cap reset)  -> expected: PASS, no ASan report.
# Same library headers for both: only the test file differs, so a crash in (1) that (2) does not have is
# located in the test. Logs land in $OUT_DIR.
set -u
OUT=${OUT_DIR:?OUT_DIR unset}
cd "$(dirname "$0")"
pv() { printf 'pv:\n\t@echo $(%s)\n' "$1" > build-asan-pv.mk; make -s --no-print-directory -f Makefile -f build-asan-pv.mk pv; }
SRCS="$(pv PPMD7_SRCS) $(pv PPMD_DICT_SRCS)"; PDIR=$(pv PPMD7_DIR); INC=$(pv INCLUDES)
echo "srcs: $SRCS dir=$PDIR inc=$INC" | tee "$OUT/srcs.txt"
printf '#include <cstdio>\nstatic struct LB { LB() { std::setvbuf(stdout, nullptr, _IOLBF, 0); } } lb_;\n' > build-asan-linebuf.h
OBJS=""
for c in $SRCS; do o="build-asan-$(basename "$c" .c).o"
  cc -O1 -g -fno-omit-frame-pointer -fsanitize=address -I. -I"$PDIR" $INC -c "$c" -o "$o" >> "$OUT/build.log" 2>&1 || { echo "FAIL cc $c"; tail -20 "$OUT/build.log"; exit 1; }
  OBJS="$OBJS $o"; done
git show 3b4b13d9:plugins/native/test_ppt_budget.cpp > build-test_ppt_budget_406.cpp
rc=0
for v in 406 head; do
  src=test_ppt_budget.cpp; [ "$v" = 406 ] && src=build-test_ppt_budget_406.cpp
  if ! c++ -std=c++17 -O1 -g -fno-omit-frame-pointer -fsanitize=address -DBOOM_PPT_TEST_GROWTH_HOOK -include build-asan-linebuf.h \
      -I. -I"$PDIR" $INC -o "build-asan-$v" "$src" $OBJS > "$OUT/compile-$v.log" 2>&1; then
    echo "FAIL compile $v"; tail -20 "$OUT/compile-$v.log"; rc=1; continue
  fi
  env -u BOOM_PRIMED_MODEL_BUDGET_MIB ASAN_OPTIONS=detect_leaks=0:abort_on_error=0 "./build-asan-$v" testdata/ppt_vectors.txt ../../src/primed-ppmd-text-dict-registry.json > "$OUT/run-$v.log" 2>&1
  r=$?
  echo "=== $v: exit $r"
  grep -n "ERROR: AddressSanitizer\|SEGV on unknown\|#[0-9] .*test_ppt_budget\|#[0-9] .*primed_ppmd" "$OUT/run-$v.log" | head -12
  echo "--- last 6 lines before any ASan report ($v):"
  awk '/AddressSanitizer/{exit} {print}' "$OUT/run-$v.log" | tail -6
  grep -h "^FAIL\|PASS (" "$OUT/run-$v.log" | tail -5
  # Under ASan the shadow memory inflates RSS, so the ONE check comparing the charge with measured RSS cannot
  # hold here (m1-run #453: charge 879,788,760 B vs RSS +974,733,312 B); it is proven by the plain build. Any
  # other FAIL, a non-zero exit with no FAIL line, or any ASan report fails this proof.
  other=$(grep '^FAIL' "$OUT/run-$v.log" | grep -v '^FAIL (' | grep -v 'the RSS the 8 threads added')
  if [ "$v" = head ]; then
    if grep -q AddressSanitizer "$OUT/run-$v.log" || [ -n "$other" ]; then rc=1; fi
    if [ $r -ne 0 ] && ! grep -q 'the RSS the 8 threads added' "$OUT/run-$v.log"; then rc=1; fi
  fi
  if [ "$v" = 406 ] && ! grep -q 'SEGV on unknown address' "$OUT/run-$v.log"; then echo "NOTE: the 3b4b13d9 test no longer crashes"; fi
done
rm -f build-asan-406 build-asan-head build-asan-linebuf.h build-test_ppt_budget_406.cpp build-asan-pv.mk $OBJS
exit $rc
