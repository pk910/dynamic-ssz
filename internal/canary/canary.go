// Package canary switches on one deliberately planted defect, for measuring
// what a fuzzer finds. Nothing is switched on unless a binary is linked with
// Enabled set to the number of a defect.
package canary

import "strconv"

// Enabled is the number of the planted defect that is switched on. It is set
// at link time: -ldflags "-X github.com/pk910/dynamic-ssz/internal/canary.Enabled=3".
var Enabled string

var active, _ = strconv.Atoi(Enabled)

// On reports whether the planted defect n is switched on.
func On(n int) bool {
	return active == n
}
