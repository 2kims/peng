//go:build pengoracle

package sqlite

// Exports for internal/tools/pengoracle, the Go reference engine of the
// Rust port (docs/rust-compat-contract.md). Built only with the
// pengoracle tag, so the public API does not change. Coordinator-owned.

// OracleForeignKeysDirective is foreignKeysDirective.
func OracleForeignKeysDirective(file, body string) (bool, error) {
	return foreignKeysDirective(file, body)
}

// OracleIsEffectivelyEmpty is isEffectivelyEmpty.
func OracleIsEffectivelyEmpty(sql string) bool { return isEffectivelyEmpty(sql) }

// OracleEncodeFKValues is encodeFKValues; vals hold nil, int64, float64,
// string or []byte, as database/sql scans them.
func OracleEncodeFKValues(vals []any) string { return encodeFKValues(vals) }

// OracleChecksum is hashSQL, the checksum recorded in peng_migrations.
func OracleChecksum(s string) string { return hashSQL(s) }
