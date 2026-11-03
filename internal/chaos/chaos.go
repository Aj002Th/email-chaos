// Package chaos rolls the probabilities and ranges used by fault injection.
package chaos

import "math/rand/v2"

// Hit reports whether a roll succeeds. Zero never hits and one always does.
// Other values use an unseeded roll, so two runs differ.
func Hit(probability float64) bool {
	if probability <= 0 {
		return false
	}
	if probability >= 1 {
		return true
	}
	return rand.Float64() < probability
}

// Int returns an integer from min to max, including both ends.
func Int(min, max int) int {
	if max <= min {
		return min
	}
	return min + rand.IntN(max-min+1)
}
