package conformance

import (
	"github.com/2kims/peng"
)

func driftCases() []caseDef {
	return []caseDef{
		{"drift_checksum_mismatch", caseDriftChecksum},
		{"drift_orphaned_migration", caseDriftOrphan},
		{"drift_clean_state", caseDriftClean},
	}
}

func bookkeepingCases() []caseDef {
	return []caseDef{
		{"mark_applied_records_without_executing", caseMarkAppliedNoExec},
		{"mark_applied_refuses_non_fresh_unless_forced", caseMarkAppliedNonFresh},
		{"mark_applied_rejects_empty_list", caseMarkAppliedEmpty},
		{"replace_applied_migrations_replaces_rows", caseReplaceApplied},
		{"replace_applied_migrations_rejects_empty_list", caseReplaceAppliedEmpty},
	}
}

func writeAlphaBeta(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	e.writeMigration(v2, "create_beta", "CREATE TABLE beta (id INTEGER PRIMARY KEY);\n", "DROP TABLE beta;\n")
}

// Editing an applied migration file is reported as a checksum
// mismatch, by Drift and by Status; Up does not re-run it.
func caseDriftChecksum(e *env) {
	writeAlphaBeta(e)
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	e.writeMigration(v1, "create_alpha",
		"-- edited after it was applied\nCREATE TABLE alpha (id INTEGER PRIMARY KEY, extra TEXT);\n",
		"DROP TABLE alpha;\n")

	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift")
	if len(rep.Issues) != 1 {
		e.r.Fatalf("Drift returned %d issues, want 1: %+v", len(rep.Issues), rep.Issues)
	}
	is := rep.Issues[0]
	e.check(is.Kind == peng.DriftChecksumChanged, "Drift kind = %s, want %s", is.Kind, peng.DriftChecksumChanged)
	e.check(is.Version == v1 && is.Name == "create_alpha", "Drift issue for %s_%s, want %s_create_alpha", is.Version, is.Name, v1)

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	byV := statusByVersion(st)
	e.check(byV[v1].ChecksumChanged, "Status: v1 ChecksumChanged = false after editing the file")
	e.check(byV[v1].AppliedChecksum != byV[v1].CurrentChecksum && byV[v1].AppliedChecksum != "",
		"Status: v1 applied %q / current %q checksums should differ", byV[v1].AppliedChecksum, byV[v1].CurrentChecksum)
	e.check(!byV[v2].ChecksumChanged, "Status: untouched v2 reported as changed")

	applied, err := p.Up(e.ctx)
	e.must(err, "Up after editing an applied file")
	e.eqInt(int64(len(applied)), 0, "Up re-applied an edited migration")
}

// An applied migration whose files are gone is reported as orphaned
// by Drift and does not appear in Status.
func caseDriftOrphan(e *env) {
	writeAlphaBeta(e)
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")
	e.removeMigration(v2, "create_beta")

	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift")
	if len(rep.Issues) != 1 {
		e.r.Fatalf("Drift returned %d issues, want 1: %+v", len(rep.Issues), rep.Issues)
	}
	is := rep.Issues[0]
	e.check(is.Kind == peng.DriftOrphaned, "Drift kind = %s, want %s", is.Kind, peng.DriftOrphaned)
	e.check(is.Version == v2 && is.Name == "create_beta", "orphan reported as %s_%s, want %s_create_beta", is.Version, is.Name, v2)

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	if len(st) != 1 || st[0].Migration.Version != v1 || !st[0].Applied {
		e.r.Errorf("Status = %+v, want only v1, applied", st)
	}
}

// A clean state reports no drift: before anything exists, and after
// every migration on disk has been applied unchanged.
func caseDriftClean(e *env) {
	p := e.open(nil)
	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift on an empty database")
	e.check(len(rep.Issues) == 0, "Drift on an empty database: %+v", rep.Issues)

	writeAlphaBeta(e)
	rep, err = p.Drift(e.ctx)
	e.must(err, "Drift with only pending migrations")
	e.check(len(rep.Issues) == 0, "Drift with only pending migrations: %+v", rep.Issues)

	_, err = p.Up(e.ctx)
	e.must(err, "Up")
	rep, err = p.Drift(e.ctx)
	e.must(err, "Drift after Up")
	e.check(len(rep.Issues) == 0, "Drift after Up: %+v", rep.Issues)
}

// MarkApplied on a fresh database records the migrations (with
// checksums) without executing their SQL.
func caseMarkAppliedNoExec(e *env) {
	writeAlphaBeta(e)
	p := e.open(nil)
	e.must(p.MarkApplied(e.ctx, e.collect(), false), "MarkApplied")

	e.tablePresent("alpha", false)
	e.tablePresent("beta", false)
	e.eqInt(e.migrationRows(), 2, "peng_migrations rows")
	e.check(e.migrationRecorded(v1) && e.migrationRecorded(v2), "MarkApplied did not record v1 and v2")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	for _, s := range st {
		e.check(s.Applied, "Status: %s not applied after MarkApplied", s.Migration.Version)
		e.recentTime(s.AppliedAt, "MarkApplied AppliedAt "+s.Migration.Version)
	}
	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift")
	e.check(len(rep.Issues) == 0, "Drift after MarkApplied (checksums must match the files): %+v", rep.Issues)

	applied, err := p.Up(e.ctx)
	e.must(err, "Up after MarkApplied")
	e.eqInt(int64(len(applied)), 0, "Up after MarkApplied applied")
	e.tablePresent("alpha", false)
}

// MarkApplied refuses a database that already has recorded
// migrations unless forced; forced, it adds only the missing ones.
func caseMarkAppliedNonFresh(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	e.writeMigration(v2, "create_beta", "CREATE TABLE beta (id INTEGER PRIMARY KEY);\n", "DROP TABLE beta;\n")
	e.writeMigration(v3, "create_gamma", "CREATE TABLE gamma (id INTEGER PRIMARY KEY);\n", "DROP TABLE gamma;\n")
	all := e.collect()

	e.mustFail(p.MarkApplied(e.ctx, all[1:], false), "MarkApplied on a non-fresh database without force")
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows after refused MarkApplied")
	e.check(!e.migrationRecorded(v2), "refused MarkApplied still recorded v2")

	e.must(p.MarkApplied(e.ctx, all, true), "forced MarkApplied including an already-recorded version")
	e.eqInt(e.migrationRows(), 3, "peng_migrations rows after forced MarkApplied")
	e.tablePresent("beta", false)
	e.tablePresent("gamma", false)

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	for _, s := range st {
		e.check(s.Applied, "Status: %s not applied after forced MarkApplied", s.Migration.Version)
	}
}

func caseMarkAppliedEmpty(e *env) {
	p := e.open(nil)
	e.mustFail(p.MarkApplied(e.ctx, nil, false), "MarkApplied with no migrations")
	e.eqInt(e.migrationRows(), 0, "peng_migrations rows")
}

// ReplaceAppliedMigrations replaces every bookkeeping row with the
// given migrations (as squash does) without executing any SQL.
func caseReplaceApplied(e *env) {
	writeAlphaBeta(e)
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	// Squash: the old files are archived and a baseline takes over.
	e.removeMigration(v1, "create_alpha")
	e.removeMigration(v2, "create_beta")
	e.writeMigration(v3, "baseline",
		"CREATE TABLE alpha (id INTEGER PRIMARY KEY);\nCREATE TABLE beta (id INTEGER PRIMARY KEY);\nCREATE TABLE from_baseline (id INTEGER);\n",
		"DROP TABLE from_baseline;\nDROP TABLE beta;\nDROP TABLE alpha;\n")

	e.must(p.ReplaceAppliedMigrations(e.ctx, e.collect()), "ReplaceAppliedMigrations")
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")
	e.check(e.migrationRecorded(v3), "baseline not recorded")
	e.check(!e.migrationRecorded(v1) && !e.migrationRecorded(v2), "old rows survived the replacement")
	e.tablePresent("alpha", true)
	e.tablePresent("beta", true)
	e.tablePresent("from_baseline", false)

	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift")
	e.check(len(rep.Issues) == 0, "Drift after replacement: %+v", rep.Issues)
	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	if len(st) != 1 || !st[0].Applied || st[0].Migration.Version != v3 {
		e.r.Errorf("Status after replacement = %+v, want only v3 applied", st)
	}
}

func caseReplaceAppliedEmpty(e *env) {
	writeAlphaBeta(e)
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")
	e.mustFail(p.ReplaceAppliedMigrations(e.ctx, nil), "ReplaceAppliedMigrations with no migrations")
	e.eqInt(e.migrationRows(), 2, "peng_migrations rows after a rejected replacement")
}
