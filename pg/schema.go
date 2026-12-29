package pg

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// SchemaDump shells out to pg_dump to produce a schema-only snapshot
// of the target database. The bookkeeping tables (peng_migrations,
// peng_seeds) are excluded; the snapshot represents only the user
// schema.
//
// Requires pg_dump on PATH. dsn must be a Postgres connection
// string that pg_dump understands (the same one used to build the
// pgxpool is fine).
func (p *Provider) SchemaDump(ctx context.Context, dsn string) (*peng.Snapshot, error) {
	if dsn == "" {
		return nil, fmt.Errorf("peng/pg: SchemaDump requires a non-empty dsn")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	// Find the head version (largest version in peng_migrations).
	var headVersion string
	var dbVersion string
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		applied, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		set, err := order.LoadEntries(p.cfg)
		if err != nil {
			return err
		}
		if set.HasFile {
			if headVersion, err = set.SnapshotHead(applied); err != nil {
				return fmt.Errorf("peng/pg: %w", err)
			}
		} else {
			for _, r := range applied {
				if r.Version > headVersion {
					headVersion = r.Version
				}
			}
		}
		return conn.QueryRow(ctx, "SELECT version()").Scan(&dbVersion)
	})
	if err != nil {
		return nil, err
	}

	sql, err := pgDumpToString(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("pg_dump failed: %w", err)
	}

	return &peng.Snapshot{
		Dialect:     peng.DialectPostgres,
		HeadVersion: headVersion,
		DumpedAt:    time.Now(),
		DBVersion:   dbVersion,
		SQL:         sql,
	}, nil
}

// SchemaPreview shows what running `peng up` would do to the live
// schema, without touching live. It mirrors live (schema + peng
// bookkeeping rows) to scratchDSN, captures that pre-state, applies
// the pending migrations on scratch, captures the post-state, and
// returns a unified diff.
//
// Empty return means there are no pending migrations or applying
// them produces no schema change (rare but possible — e.g. a
// migration that only inserts data via a seed-like ALTER... DEFAULT).
//
// scratchDSN must point at an empty database peng does NOT create
// or drop — caller's responsibility.
func (p *Provider) SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error) {
	if liveDSN == "" || scratchDSN == "" {
		return "", fmt.Errorf("peng/pg: SchemaPreview requires non-empty liveDSN and scratchDSN")
	}
	if liveDSN == scratchDSN {
		return "", fmt.Errorf("peng/pg: SchemaPreview: liveDSN and scratchDSN must be different databases")
	}

	scratchPool, err := pgxpool.New(ctx, scratchDSN)
	if err != nil {
		return "", fmt.Errorf("connect scratch: %w", err)
	}
	defer scratchPool.Close()

	// Step 1: Mirror live's state (schema + peng_migrations rows)
	// onto scratch. After this, scratch == live; peng sees the
	// same set of applied migrations.
	if err := p.mirrorLiveToScratch(ctx, scratchPool, liveDSN); err != nil {
		return "", fmt.Errorf("mirror live → scratch: %w", err)
	}

	// Step 2: Capture pre-state.
	pre, err := pgDumpToString(ctx, scratchDSN)
	if err != nil {
		return "", fmt.Errorf("pg_dump pre: %w", err)
	}

	// Step 3: Apply pending migrations on scratch.
	scratch, err := NewProvider(p.cfg, scratchPool, WithoutLocker())
	if err != nil {
		return "", fmt.Errorf("scratch provider: %w", err)
	}
	if _, err := scratch.UpUnordered(ctx); err != nil {
		return "", fmt.Errorf("apply pending to scratch: %w", err)
	}

	// Step 4: Capture post-state.
	post, err := pgDumpToString(ctx, scratchDSN)
	if err != nil {
		return "", fmt.Errorf("pg_dump post: %w", err)
	}

	preNorm := normalizeDump(pre)
	postNorm := normalizeDump(post)
	if preNorm == postNorm {
		return "", nil
	}

	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(preNorm),
		B:        difflib.SplitLines(postNorm),
		FromFile: "before (live)",
		ToFile:   "after (live + pending)",
		Context:  3,
	})
}

// SchemaPreviewModels is [SchemaPreview] plus the typed schema models
// from both sides. Used by peng-tui's diagram-diff modal so the
// client can render a colored "after" diagram + per-table delta drawer
// without re-issuing introspection requests.
//
// Returns the same unified-diff text as [SchemaPreview]; `before` is
// the live schema model; `after` is the scratch schema model after
// pending migrations have been applied. Auto-scratch handling stays
// with the caller (handlers wrap this in [WithAutoScratch] when no
// scratch DSN is configured).
func (p *Provider) SchemaPreviewModels(ctx context.Context, liveDSN, scratchDSN string) (diff string, before, after *peng.Schema, err error) {
	if liveDSN == "" || scratchDSN == "" {
		err = fmt.Errorf("peng/pg: SchemaPreviewModels requires non-empty liveDSN and scratchDSN")
		return
	}
	if liveDSN == scratchDSN {
		err = fmt.Errorf("peng/pg: SchemaPreviewModels: liveDSN and scratchDSN must be different databases")
		return
	}

	// 1. Run the standard preview. This leaves the scratch DB in the
	//    post-migration ("after") state.
	diff, err = p.SchemaPreview(ctx, liveDSN, scratchDSN)
	if err != nil {
		return "", nil, nil, fmt.Errorf("schema preview: %w", err)
	}

	// 2. Live model = "before".
	before, err = p.SchemaModel(ctx)
	if err != nil {
		return diff, nil, nil, fmt.Errorf("schema model (live): %w", err)
	}

	// 3. Scratch model = "after". Reopens the pool — SchemaPreview
	//    closed its own. Done in this order so the live introspection
	//    runs while scratch is dropping (auto-scratch caller may have
	//    its own teardown; we don't depend on its timing).
	scratchPool, err := pgxpool.New(ctx, scratchDSN)
	if err != nil {
		return diff, before, nil, fmt.Errorf("connect scratch for after: %w", err)
	}
	defer scratchPool.Close()
	after, err = SchemaModelFromPool(ctx, scratchPool)
	if err != nil {
		return diff, before, nil, fmt.Errorf("schema model (scratch): %w", err)
	}
	return diff, before, after, nil
}

// mirrorLiveToScratch loads live's schema into scratch and copies
// live's peng_migrations rows so scratch's Provider sees the same
// "what's already applied" set.
func (p *Provider) mirrorLiveToScratch(ctx context.Context, scratchPool *pgxpool.Pool, liveDSN string) error {
	schema, err := pgDumpToString(ctx, liveDSN)
	if err != nil {
		return fmt.Errorf("pg_dump live: %w", err)
	}

	conn, err := scratchPool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire scratch conn: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "SET search_path TO public"); err != nil {
		return fmt.Errorf("set search_path: %w", err)
	}
	if _, err := conn.Exec(ctx, schema); err != nil {
		return fmt.Errorf("exec live schema on scratch: %w", err)
	}
	// pg_dump's first statement resets search_path; restore.
	if _, err := conn.Exec(ctx, "SET search_path TO public"); err != nil {
		return fmt.Errorf("restore search_path: %w", err)
	}

	// Copy peng_migrations rows from live to scratch so scratch's
	// Provider.Up sees the same "already applied" set.
	var applied []peng.MigrationRecord
	err = p.withConnAndLock(ctx, func(lconn pgxConn) error {
		if err := p.store.EnsureTables(ctx, lconn); err != nil {
			return err
		}
		var listErr error
		applied, listErr = p.store.ListMigrations(ctx, lconn)
		return listErr
	})
	if err != nil {
		return fmt.Errorf("read live bookkeeping: %w", err)
	}

	if err := p.store.EnsureTables(ctx, conn); err != nil {
		return fmt.Errorf("ensure scratch tables: %w", err)
	}
	for _, r := range applied {
		if err := p.store.InsertMigration(ctx, conn, r.Version, r.Name, r.DurationMs, r.Checksum); err != nil {
			return fmt.Errorf("copy bookkeeping row %s: %w", r.Version, err)
		}
	}
	return nil
}

// SchemaDiff compares the live database to what peng's migrations
// declare. It applies every migration against scratchDSN (which must
// point at an empty database peng does NOT create or drop —
// caller's responsibility), pg_dumps both databases, normalizes
// pg_dump's noise out, and returns a unified diff.
//
// Returns an empty string when the two schemas match after
// normalization. Otherwise the returned string is a unified diff
// where `-` lines are in live but not migrations (suspicious;
// possible manual edits to the live DB) and `+` lines are in
// migrations but not live (unapplied migrations or manual deletions
// from live).
//
// Requires pg_dump on PATH. The peng bookkeeping tables
// (peng_migrations, peng_seeds) are excluded from both dumps
// because their differences are noise — they exist on both sides
// with different contents (apply order, durations).
func (p *Provider) SchemaDiff(ctx context.Context, liveDSN, scratchDSN string) (string, error) {
	if liveDSN == "" || scratchDSN == "" {
		return "", fmt.Errorf("peng/pg: SchemaDiff requires non-empty liveDSN and scratchDSN")
	}
	if liveDSN == scratchDSN {
		return "", fmt.Errorf("peng/pg: SchemaDiff: liveDSN and scratchDSN must point to different databases (the scratch is destructively populated with migrations)")
	}

	// Apply migrations against the scratch database.
	scratchPool, err := pgxpool.New(ctx, scratchDSN)
	if err != nil {
		return "", fmt.Errorf("connect scratch: %w", err)
	}
	defer scratchPool.Close()

	scratch, err := NewProvider(p.cfg, scratchPool, WithoutLocker())
	if err != nil {
		return "", fmt.Errorf("scratch provider: %w", err)
	}
	if _, err := scratch.UpUnordered(ctx); err != nil {
		return "", fmt.Errorf("apply migrations to scratch: %w", err)
	}

	liveDump, err := pgDumpToString(ctx, liveDSN)
	if err != nil {
		return "", fmt.Errorf("pg_dump live: %w", err)
	}
	scratchDump, err := pgDumpToString(ctx, scratchDSN)
	if err != nil {
		return "", fmt.Errorf("pg_dump scratch: %w", err)
	}

	liveNorm := normalizeDump(liveDump)
	scratchNorm := normalizeDump(scratchDump)
	if liveNorm == scratchNorm {
		return "", nil
	}

	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(liveNorm),
		B:        difflib.SplitLines(scratchNorm),
		FromFile: "live",
		ToFile:   "migrations",
		Context:  3,
	})
}

// pgDumpToString runs pg_dump --schema-only against dsn and returns
// the output as a string. peng bookkeeping tables are excluded.
// The output is sanitized for replay against the same server:
//   - psql metacommands (\restrict, \unrestrict) always stripped
//   - SETs targeting GUCs the server doesn't support (e.g.
//     transaction_timeout on PG<18) stripped based on the actual
//     server_version_num queried from `dsn`
func pgDumpToString(ctx context.Context, dsn string) (string, error) {
	cmd := exec.CommandContext(ctx, "pg_dump",
		"--schema-only",
		"--no-owner",
		"--no-privileges",
		"--no-comments",
		"--exclude-table=peng_migrations",
		"--exclude-table=peng_seeds",
		dsn,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w\n%s", err, stderr.String())
	}
	// Query the server to know which GUCs it can accept. If the version
	// lookup fails (transient connection issue, permission), fall back
	// to versionNumUnknown which strips every known-incompatible GUC
	// — safer to strip an unnecessary line than to fail the replay.
	serverVer, _ := queryServerVersionNum(ctx, dsn)
	return sanitizePgDumpOutput(string(out), serverVer), nil
}

// queryServerVersionNum opens a short-lived connection to the given DSN
// and reads the server_version_num GUC. Returns (versionNumUnknown, err)
// when the query fails for any reason (UI is unchanged either way —
// sanitize is conservative).
func queryServerVersionNum(ctx context.Context, dsn string) (int, error) {
	cfg, err := pgxParseConfig(dsn)
	if err != nil {
		return versionNumUnknown, err
	}
	conn, err := pgxConnect(ctx, cfg)
	if err != nil {
		return versionNumUnknown, err
	}
	defer conn.Close(ctx)
	var s string
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')").Scan(&s); err != nil {
		return versionNumUnknown, err
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return versionNumUnknown, err
	}
	return n, nil
}

// pgx indirection so test code can swap stubs in the future without
// us reaching into the pgx package across files.
var (
	pgxParseConfig = pgx.ParseConfig
	pgxConnect     = pgx.ConnectConfig
)

// versionNumUnknown is used when we couldn't determine the server's
// version_num. Strip rules treat "unknown" as "older than every
// known-introduction-version," so we strip more rather than less.
const versionNumUnknown = 0

// normalizeDump strips pg_dump output of differences that are noise
// for schema comparison: psql metacommands, SET statements, comment
// lines, blank lines. What remains is the DDL itself.
func normalizeDump(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, `\`),
			strings.HasPrefix(trimmed, "SET "),
			strings.HasPrefix(trimmed, "SELECT pg_catalog.set_config("),
			strings.HasPrefix(trimmed, "--"),
			trimmed == "":
			continue
		}
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	return sb.String()
}

// sanitizePgDumpOutput strips both psql metacommands AND `SET <guc>`
// lines for GUCs the target server doesn't support. The latter avoids
// "unrecognized configuration parameter" errors when replaying a dump
// from a newer pg_dump onto an older server (e.g. pg_dump 18 emits
// `SET transaction_timeout = 0` which PG<18 rejects).
//
// To handle a new server-version-vs-GUC mismatch, add a row to
// gucIntroducedAt below; everything else is automatic.
func sanitizePgDumpOutput(s string, serverVersionNum int) string {
	forbidden := forbiddenGUCsFor(serverVersionNum)
	var sb strings.Builder
	sb.Grow(len(s))
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, `\`) {
			continue
		}
		if len(forbidden) > 0 && isForbiddenSet(trimmed, forbidden) {
			continue
		}
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	return sb.String()
}

// gucIntroducedAt records the server_version_num at which a GUC first
// became available. SETs targeting these only get stripped when the
// target server is older than the introduction version.
//
// Adding entries here is the canonical fix for "pg_dump N emits a SET
// that PG<N rejects." Default-only GUCs (where the value matches the
// implicit default, so stripping is a no-op even on newer servers) are
// preferred but not required — the dump only ever emits the default.
var gucIntroducedAt = map[string]int{
	"transaction_timeout": 180000, // PG18
}

// forbiddenGUCsFor returns the set of GUC names the given server can't
// accept. Server version 0 ("unknown") returns everything in the map —
// conservative: when we don't know, strip more rather than less.
func forbiddenGUCsFor(serverVersionNum int) []string {
	out := make([]string, 0, len(gucIntroducedAt))
	for guc, minVer := range gucIntroducedAt {
		if serverVersionNum < minVer {
			out = append(out, guc)
		}
	}
	return out
}

// isForbiddenSet reports whether `line` is a `SET <name> ...` targeting
// one of `names`.
func isForbiddenSet(line string, names []string) bool {
	lower := strings.ToLower(line)
	if !strings.HasPrefix(lower, "set ") {
		return false
	}
	rest := strings.TrimSpace(lower[len("set "):])
	for _, name := range names {
		if strings.HasPrefix(rest, name) {
			tail := rest[len(name):]
			if tail == "" || tail[0] == ' ' || tail[0] == '=' || tail[0] == '\t' {
				return true
			}
		}
	}
	return false
}

// snapshotMigrations returns the migrations a snapshot with the given
// head contains: those up to it in the migration order file or, without
// one, those with a version up to it.
func snapshotMigrations(cfg peng.Config, head string) ([]peng.Migration, error) {
	set, err := order.Load(cfg)
	if err != nil {
		return nil, err
	}
	if set.HasFile {
		out, err := set.ThroughHead(head)
		if err != nil {
			return nil, fmt.Errorf("peng/pg: %w", err)
		}
		return out, nil
	}
	var out []peng.Migration
	for _, m := range set.Migrations {
		if m.Version <= head {
			out = append(out, m)
		}
	}
	return out, nil
}

// SchemaApply runs a snapshot against a fresh database. Refuses if
// peng_migrations already has any rows (use `peng up` to advance
// a non-fresh database). On success, every migration on disk with
// version <= snapshot.HeadVersion is recorded with an empty checksum
// — a sentinel meaning "applied via snapshot, not via Up." Drift
// detection ignores empty checksums, so backfilled rows don't
// trigger false positives.
func (p *Provider) SchemaApply(ctx context.Context, snap *peng.Snapshot) error {
	if snap == nil {
		return fmt.Errorf("peng/pg: snapshot must not be nil")
	}
	if snap.Dialect != peng.DialectPostgres {
		return fmt.Errorf("peng/pg: snapshot dialect %q is not postgres", snap.Dialect)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		existing, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if len(existing) > 0 {
			return fmt.Errorf("peng/pg: refusing to apply snapshot to a non-fresh database (peng_migrations already has %d row(s)). Use `peng up` to advance an existing database", len(existing))
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer tx.Rollback(ctx)

		if _, err := tx.Exec(ctx, snap.SQL); err != nil {
			return fmt.Errorf("exec snapshot SQL: %w", err)
		}
		// pg_dump emits SET search_path = '' at the top of its output
		// (a hardening default since pg 14). Reset to public for the
		// rest of this tx so InsertMigration's "INSERT INTO
		// peng_migrations" can find the table.
		if _, err := tx.Exec(ctx, "SET LOCAL search_path = public"); err != nil {
			return fmt.Errorf("restore search_path: %w", err)
		}

		inSnapshot, err := snapshotMigrations(p.cfg, snap.HeadVersion)
		if err != nil {
			return err
		}
		backfilled := 0
		for _, m := range inSnapshot {
			if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, ""); err != nil {
				return fmt.Errorf("backfill bookkeeping for %s_%s: %w", m.Version, m.Name, err)
			}
			backfilled++
		}
		if backfilled == 0 && snap.HeadVersion != "" {
			p.logger.Warn("peng/pg: snapshot has head_version but no migration files match — backfilled 0 rows",
				"head_version", snap.HeadVersion)
		}

		return tx.Commit(ctx)
	})
}
