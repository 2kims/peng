package conformance

import "testing"

// runCases is implemented by task P1-d. Until then the suite has no
// cases; the verifier's required_tests keep an empty suite from
// passing a task that depends on it.
func runCases(t *testing.T, d Dialect) {
	t.Helper()
	t.Logf("conformance: no cases yet for %s", d.Name)
}
