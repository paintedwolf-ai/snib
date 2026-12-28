//go:build crosslang

package tsfacts_test

import "testing"

// TestConformanceMode3GoWithTSFacts runs Mode 3 (Go with TypeScript facts via
// tsfacts) using the single authoritative conformance harness.
func TestConformanceMode3GoWithTSFacts(t *testing.T) {
	t.Parallel()
	runConformanceMode(t, modeGoWithTS)
}
