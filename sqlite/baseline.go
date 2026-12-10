package sqlite

import (
	"strings"

	"github.com/2kims/peng"
)

var _ peng.BaselineWrapper = (*Provider)(nil)

// emptyBaseline is the body of a baseline taken from a database with
// no user schema. `peng up` rejects an empty migration file, so the
// baseline is an explicit no-op instead.
const emptyBaseline = "-- peng: the schema was empty when this baseline was taken.\nSELECT 1;\n"

// WrapBaseline implements peng.BaselineWrapper. A SQLite schema dump
// (DumpSchema) replays as it is inside a migration's transaction, so
// unlike Postgres nothing needs restoring afterwards: the dump is
// returned ending in exactly one newline. An empty dump becomes a
// `SELECT 1;` no-op, because `peng up` refuses an empty migration.
func (p *Provider) WrapBaseline(dump string) string {
	dump = strings.TrimRight(dump, "\r\n\t ")
	if strings.TrimSpace(dump) == "" {
		return emptyBaseline
	}
	return dump + "\n"
}
