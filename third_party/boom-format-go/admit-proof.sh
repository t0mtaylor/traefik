#!/bin/sh
# m1-run entrypoint (cpu lane, after ci-cache.sh all built libboom_lz + the web dictionaries at REF):
# the Go 0x28 admission-wait opt-in (ffi >= 13900) and the named -3 reason.
#   1. the split + opt-in tests, and TestPrimedTextConcurrentDecode 5 runs in a row (-count=5);
#   2. TestPrimedTextTightCapAdmission: a cap DERIVED from boom_primed_server_cap_bytes3 (1 thread + 10%), where
#      24 concurrent decodes wait (opt-in) or are refused by name (wait 0);
#   3. the MUTANT (-tags boom_mut_no_admit_wait): TestPrimedTextAdmitWaitOptIn MUST fail.
set -u
# No fixed cap: m1-run #614's 160 MiB was below ONE decode's working set, so every decode was refused at once.
cd plugins/go
export BOOM_PRIMED_TEXT_DICT_DIR="$PWD/../native/build/web-ppmd-dicts"
unset BOOM_PRIMED_ADMIT_WAIT_MS
RUN='TestPrimedTextConcurrentDecode|TestPrimedTextAdmitWaitOptIn|TestPrimedTextRefusalReasonIsSplit|TestPrimedTextTightCapAdmission|TestPrimedModelMemoryCapRefusalIsNamed|TestPrimedModelBudgetErrClassifies'
echo "=== 1. default cap, -count=5"
go test -tags boom_native -count=5 -v -run "$RUN" . || { echo "FAIL step 1"; exit 1; }
# step 2 (a fixed tight cap) is gone: TestPrimedTextTightCapAdmission derives its cap from the library (lead 2026-11-24).
echo "=== 3. MUTANT (no opt-in)"
if go test -tags 'boom_native boom_mut_no_admit_wait' -count=1 -v -run TestPrimedTextAdmitWaitOptIn . > "${OUT_DIR:-.}/admit-mut.log" 2>&1; then
  cat "${OUT_DIR:-.}/admit-mut.log"; echo "FAIL mutant (no admission-wait opt-in) PASSED"; exit 1
fi
grep -q -- '--- FAIL: TestPrimedTextAdmitWaitOptIn' "${OUT_DIR:-.}/admit-mut.log" || { cat "${OUT_DIR:-.}/admit-mut.log"; echo "FAIL mutant failed, but not on TestPrimedTextAdmitWaitOptIn"; exit 1; }
grep -- '--- FAIL\|effective admission wait' "${OUT_DIR:-.}/admit-mut.log"
echo "ok   mutant (no opt-in) fails on TestPrimedTextAdmitWaitOptIn"
echo "PASS admit-proof"
