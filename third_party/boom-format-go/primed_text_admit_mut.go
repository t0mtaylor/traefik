//go:build cgo && boom_native && boom_mut_no_admit_wait

package boom

// MUTANT (test only): the admission-wait opt-in is skipped.
const primedTextNoAdmitWait = true
