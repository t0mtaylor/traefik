#!/bin/sh
# m1-run entrypoint: the 0x27 / 0x29 primed-model budget proof (ffi 13700).
#   1. build libboom_lz + the encode CLIs (serial: the CLIs link the dylib);
#   2. make test-jpd-budget (snapshots charged, idle 0x27 reclaimed under budget pressure, hostile 0x27 / 0x29 growth charged or -3, the default-cap
#      0x27 + 0x29 + ppt_html_all sequence, and BOTH mutants must fail);
#   3. the existing 0x27 / 0x29 vectors still byte-exact: test-json-ppmd-floor, test-json-struct,
#      test-ppmd-dict-cache (with its own mutant);
#   4. the encoders still byte-identical to the JS reference (scripts/check-jsp-encode-identity.mjs --quick):
#      they now go through the cached snapshot instead of ppmd7_encode_primed.
# Logs + the hostile frames land in $OUT_DIR.
set -eu
OUT=${OUT_DIR:?OUT_DIR unset}
cd "$(dirname "$0")"
make > "$OUT/build.log" 2>&1 || { tail -40 "$OUT/build.log"; exit 1; }
rc=0
for t in test-jpd-budget test-json-ppmd-floor test-json-struct test-ppmd-dict-cache; do
  if make "$t" > "$OUT/$t.log" 2>&1; then echo "PASS $t"; else echo "FAIL $t"; tail -30 "$OUT/$t.log"; rc=1; fi
done
grep -h "^measure\|^FAIL\|^ok   mutant\|PASS (" "$OUT/test-jpd-budget.log" || true
cp build/jpd_hostile_27.boom build/jpd_hostile_29.boom "$OUT/" 2>/dev/null || true
cd ../..
if node scripts/check-jsp-encode-identity.mjs --quick > "$OUT/identity.log" 2>&1; then echo "PASS encode identity (native = JS)"; else echo "FAIL encode identity"; tail -30 "$OUT/identity.log"; rc=1; fi
tail -3 "$OUT/identity.log"
exit $rc
