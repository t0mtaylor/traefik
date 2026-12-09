//go:build cgo && boom_native && !boom_mut_no_admit_wait

package boom

// primedTextNoAdmitWait is true only in the MUTANT build (-tags boom_mut_no_admit_wait), which skips the
// admission-wait opt-in: TestPrimedTextConcurrentDecode must then fail under the unit-rows memory cap.
const primedTextNoAdmitWait = false
