package gindog

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
)

// Snapshot is a point-in-time schema dump produced by
// `gindog schema dump`. Applying a snapshot fast-forwards a fresh
// database to the state it had when the snapshot was taken, then
// backfills gindog_migrations rows for every migration up through
// HeadVersion so subsequent `gindog up` runs only apply post-snapshot
// migrations.
//
// Snapshots are NOT migrations. They are a separate concept that
// preserves the immutability invariant migrations rely on (see #5
// drift detection — migrations are write-once because their
// checksums are tracked). Snapshots may be regenerated at any time.
type Snapshot struct {
	// Dialect identifies which database engine produced this snapshot.
	// SchemaApply refuses cross-dialect application.
	Dialect string
	// HeadVersion is the largest version in gindog_migrations at
	// dump time. SchemaApply backfills bookkeeping rows for every
	// migration with version <= HeadVersion.
	HeadVersion string
	// DumpedAt is the wall-clock time the snapshot was produced.
	DumpedAt time.Time
	// DBVersion is the source server version string, captured for
	// diagnostic value.
	DBVersion string
	// SQL is the schema-only DDL body. gindog bookkeeping tables
	// (gindog_migrations, gindog_seeds) are NOT included — the
	// snapshot is the user schema only.
	SQL string
}

// snapshotHeaderTemplate is what every gindog-written snapshot begins
// with. Each line is a SQL comment so the file is valid SQL, but the
// `-- gindog:` prefix lets ReadSnapshot parse the metadata back.
const snapshotHeaderTemplate = `-- gindog:snapshot
-- gindog:dialect = %s
-- gindog:head_version = %s
-- gindog:dumped_at = %s
-- gindog:db_version = %s
--
-- This file is a schema snapshot, NOT a migration. Do not edit by hand.
-- Regenerate:               gindog schema dump
-- Apply (fresh DBs only):   gindog schema apply
`

// WriteTo writes the snapshot to path: header + SQL body.
func (s *Snapshot) WriteTo(path string) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, snapshotHeaderTemplate,
		s.Dialect, s.HeadVersion, s.DumpedAt.UTC().Format(time.RFC3339), s.DBVersion)
	sb.WriteString("\n")
	sb.WriteString(s.SQL)
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

// ReadSnapshot loads a snapshot from path, parsing the gindog: header.
// Returns an error if the required headers (dialect, head_version)
// are missing.
func ReadSnapshot(path string) (*Snapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	snap := &Snapshot{}
	var body strings.Builder
	inHeader := true

	scanner := bufio.NewScanner(f)
	// Snapshots from real schemas can run into the MB; bump beyond the
	// default 64KB line limit.
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		if inHeader {
			if v, ok := strings.CutPrefix(line, "-- gindog:"); ok {
				key, val := splitKV(v)
				switch key {
				case "snapshot":
					// marker line; nothing to set
				case "dialect":
					snap.Dialect = val
				case "dumped_at":
					snap.DumpedAt, _ = time.Parse(time.RFC3339, val)
				case "head_version":
					snap.HeadVersion = val
				case "db_version":
					snap.DBVersion = val
				}
				continue
			}
			// Other comment / blank lines between the metadata and
			// the body — skip them but stay in header mode until we
			// see actual SQL.
			if strings.HasPrefix(line, "--") || strings.TrimSpace(line) == "" {
				continue
			}
			inHeader = false
		}
		body.WriteString(line)
		body.WriteString("\n")
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	snap.SQL = body.String()
	if snap.Dialect == "" || snap.HeadVersion == "" {
		return nil, fmt.Errorf("gindog: snapshot file %s missing required header (gindog:dialect, gindog:head_version)", path)
	}
	return snap, nil
}

func splitKV(s string) (string, string) {
	eq := strings.Index(s, "=")
	if eq < 0 {
		return strings.TrimSpace(s), ""
	}
	return strings.TrimSpace(s[:eq]), strings.TrimSpace(s[eq+1:])
}
