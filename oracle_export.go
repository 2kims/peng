//go:build pengoracle

package peng

// Exports for internal/tools/pengoracle, the Go reference engine of the
// Rust port (docs/rust-compat-contract.md). Built only with the
// pengoracle tag, so the public API does not change. Coordinator-owned.

// OracleParseFilename reports whether name matches the migration file
// pattern and returns its version, name and direction.
func OracleParseFilename(name string) (version, migName, direction string, ok bool) {
	m := migrationFilePattern.FindStringSubmatch(name)
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}
