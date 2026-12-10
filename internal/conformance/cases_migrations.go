package conformance

import (
	"strconv"
	"time"

	"github.com/2kims/peng"
)

func migrationCases() []caseDef {
	return []caseDef{
		{"up_applies_all_in_version_order", caseUpAppliesInOrder},
		{"up_again_is_noop", caseUpAgainNoop},
		{"down_reverts_most_recent", caseDownRevertsMostRecent},
		{"down_with_nothing_applied", caseDownNothingApplied},
		{"down_then_up_reapplies", caseDownThenUp},
		{"status_applied_and_pending", caseStatusAppliedAndPending},
		{"failing_migration_leaves_nothing", caseFailingMigrationAtomic},
		{"later_failure_keeps_earlier_applied", caseLaterFailureKeepsEarlier},
		{"out_of_order_pending_rejected", caseOutOfOrderRejected},
		{"failing_down_keeps_applied", caseFailingDownKeepsApplied},
		{"empty_migration_rejected", caseEmptyMigrationRejected},
		{migrationAtomicityCase, caseMigrationBookkeepingAtomic},
		{"migration_applied_at_round_trips", caseMigrationAppliedAtRoundTrips},
	}
}

// Up from an empty database applies every migration in version order.
// The files are written in reverse order, each migration logs its
// position in apply_log, and v3 depends on v2's table, so any other
// order fails or is visible.
func caseUpAppliesInOrder(e *env) {
	e.writeMigration(v3, "add_books",
		"CREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER NOT NULL REFERENCES authors (id));\n"+
			"INSERT INTO apply_log (seq, version) VALUES ((SELECT COUNT(*) FROM apply_log) + 1, 'v3');\n",
		"DROP TABLE books;\n")
	e.writeMigration(v2, "add_authors",
		"CREATE TABLE authors (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n"+
			"INSERT INTO apply_log (seq, version) VALUES ((SELECT COUNT(*) FROM apply_log) + 1, 'v2');\n",
		"DROP TABLE authors;\n")
	e.writeMigration(v1, "create_log",
		"CREATE TABLE apply_log (seq INTEGER NOT NULL, version TEXT NOT NULL);\n"+
			"INSERT INTO apply_log (seq, version) VALUES (1, 'v1');\n",
		"DROP TABLE apply_log;\n")

	p := e.open(nil)
	applied, err := p.Up(e.ctx)
	e.must(err, "Up")
	e.eqStrings(migVersions(applied), []string{v1, v2, v3}, "Up returned versions")

	for i, tag := range []string{"v1", "v2", "v3"} {
		e.eqInt(e.count("apply_log", "version = '"+tag+"' AND seq = "+strconv.Itoa(i+1)), 1,
			"apply_log position of "+tag)
	}
	e.tablePresent("authors", true)
	e.tablePresent("books", true)
	e.eqInt(e.migrationRows(), 3, "peng_migrations rows")
	for _, v := range []string{v1, v2, v3} {
		e.check(e.migrationRecorded(v), "migration %s not recorded", v)
	}

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	e.eqInt(int64(len(st)), 3, "Status entries")
	for _, s := range st {
		e.check(s.Applied, "Status: %s not applied", s.Migration.Version)
	}
}

// A second Up applies nothing and changes nothing.
func caseUpAgainNoop(e *env) {
	e.writeMigration(v1, "create_counter",
		"CREATE TABLE counter (n INTEGER NOT NULL);\nINSERT INTO counter (n) VALUES (1);\n",
		"DROP TABLE counter;\n")
	e.writeMigration(v2, "bump_counter",
		"INSERT INTO counter (n) VALUES (2);\n",
		"DELETE FROM counter WHERE n = 2;\n")
	p := e.open(nil)
	first, err := p.Up(e.ctx)
	e.must(err, "first Up")
	e.eqInt(int64(len(first)), 2, "first Up applied")

	second, err := p.Up(e.ctx)
	e.must(err, "second Up")
	e.eqInt(int64(len(second)), 0, "second Up applied")
	e.eqInt(e.count("counter", ""), 2, "counter rows after second Up")
	e.eqInt(e.migrationRows(), 2, "peng_migrations rows")

	// A new Provider instance sees the same state.
	third, err := e.open(nil).Up(e.ctx)
	e.must(err, "Up from a new Provider")
	e.eqInt(int64(len(third)), 0, "Up from a new Provider applied")
	e.eqInt(e.count("counter", ""), 2, "counter rows after third Up")
}

// Down reverts only the most recent migration, then the one before.
func caseDownRevertsMostRecent(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	e.writeMigration(v2, "create_beta", "CREATE TABLE beta (id INTEGER PRIMARY KEY);\n", "DROP TABLE beta;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	m, err := p.Down(e.ctx)
	e.must(err, "first Down")
	if m == nil {
		e.r.Fatalf("first Down returned no migration")
		return
	}
	e.check(m.Version == v2 && m.Name == "create_beta", "first Down reverted %s_%s, want %s_create_beta", m.Version, m.Name, v2)
	e.tablePresent("beta", false)
	e.tablePresent("alpha", true)
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows after first Down")
	e.check(e.migrationRecorded(v1), "v1 must still be recorded")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	byV := statusByVersion(st)
	e.check(byV[v1].Applied, "Status: v1 should be applied")
	e.check(!byV[v2].Applied, "Status: v2 should be pending")

	m, err = p.Down(e.ctx)
	e.must(err, "second Down")
	if m == nil {
		e.r.Fatalf("second Down returned no migration")
		return
	}
	e.check(m.Version == v1, "second Down reverted %s, want %s", m.Version, v1)
	e.tablePresent("alpha", false)
	e.eqInt(e.migrationRows(), 0, "peng_migrations rows after second Down")
}

// Down with nothing applied is a no-op returning no migration.
func caseDownNothingApplied(e *env) {
	p := e.open(nil)
	m, err := p.Down(e.ctx)
	e.must(err, "Down on an empty database with no migrations")
	e.check(m == nil, "Down on an empty database returned %+v, want nil", m)

	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	m, err = p.Down(e.ctx)
	e.must(err, "Down with a pending migration")
	e.check(m == nil, "Down with nothing applied returned %+v, want nil", m)
	e.tablePresent("alpha", false)
	e.eqInt(e.migrationRows(), 0, "peng_migrations rows")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	e.eqInt(int64(len(st)), 1, "Status entries")
	if len(st) == 1 {
		e.check(!st[0].Applied, "Status: v1 should be pending")
	}
}

// Down then Up re-applies the reverted migration.
func caseDownThenUp(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")
	_, err = p.Down(e.ctx)
	e.must(err, "Down")
	e.tablePresent("alpha", false)

	applied, err := p.Up(e.ctx)
	e.must(err, "second Up")
	e.eqStrings(migVersions(applied), []string{v1}, "second Up applied")
	e.tablePresent("alpha", true)
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")
}

// Status lists every migration on disk in version order with its
// applied state, timestamps and checksums.
func caseStatusAppliedAndPending(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	e.writeMigration(v2, "create_beta", "CREATE TABLE beta (id INTEGER PRIMARY KEY);\n", "DROP TABLE beta;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")
	e.writeMigration(v3, "create_gamma", "CREATE TABLE gamma (id INTEGER PRIMARY KEY);\n", "DROP TABLE gamma;\n")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	if len(st) != 3 {
		e.r.Fatalf("Status returned %d entries, want 3", len(st))
	}
	wantNames := []string{"create_alpha", "create_beta", "create_gamma"}
	for i, v := range []string{v1, v2, v3} {
		e.check(st[i].Migration.Version == v && st[i].Migration.Name == wantNames[i],
			"Status[%d] = %s_%s, want %s_%s", i, st[i].Migration.Version, st[i].Migration.Name, v, wantNames[i])
		e.check(st[i].CurrentChecksum != "", "Status[%d]: empty CurrentChecksum", i)
		e.check(!st[i].ChecksumChanged, "Status[%d]: ChecksumChanged on an untouched file", i)
		e.check(!st[i].OutOfOrder, "Status[%d]: OutOfOrder for an in-order migration", i)
	}
	for i := 0; i < 2; i++ {
		e.check(st[i].Applied, "Status[%d] should be applied", i)
		e.recentTime(st[i].AppliedAt, "Status["+st[i].Migration.Version+"].AppliedAt")
		e.check(st[i].DurationMs >= 0, "Status[%d]: negative DurationMs %d", i, st[i].DurationMs)
		e.check(st[i].AppliedChecksum == st[i].CurrentChecksum,
			"Status[%d]: AppliedChecksum %q != CurrentChecksum %q", i, st[i].AppliedChecksum, st[i].CurrentChecksum)
	}
	e.check(!st[0].AppliedAt.After(st[1].AppliedAt), "v1 AppliedAt %s is after v2 AppliedAt %s", st[0].AppliedAt, st[1].AppliedAt)
	e.check(!st[2].Applied, "Status[2] should be pending")
	e.check(st[2].AppliedAt.IsZero(), "pending migration has AppliedAt %s", st[2].AppliedAt)
	e.check(st[2].AppliedChecksum == "", "pending migration has AppliedChecksum %q", st[2].AppliedChecksum)
	e.check(st[0].CurrentChecksum != st[1].CurrentChecksum, "different files share a checksum")
}

// failAtRuntime is SQL that parses but fails when it executes (a
// duplicate primary key), after creating a table and inserting into
// it. A syntax error is not enough to prove rollback: a database may
// reject a whole batch at parse time before any statement runs.
func failAtRuntime(table string) string {
	return "CREATE TABLE " + table + " (id INTEGER PRIMARY KEY);\n" +
		"INSERT INTO " + table + " (id) VALUES (1);\n" +
		"INSERT INTO " + table + " (id) VALUES (1);\n"
}

// A migration that fails at runtime partway (after a CREATE TABLE, an
// INSERT into it and an INSERT into an existing table succeeded)
// leaves neither the table, nor the rows, nor a bookkeeping row.
func caseFailingMigrationAtomic(e *env) {
	e.exec("CREATE TABLE existing (label TEXT NOT NULL);")
	e.writeMigration(v1, "half_done",
		"INSERT INTO existing (label) VALUES ('from the failed migration');\n"+failAtRuntime("half_done"),
		"DROP TABLE half_done;\n")
	p := e.open(nil)
	applied, err := p.Up(e.ctx)
	e.mustFail(err, "Up with a migration that fails at runtime")
	e.eqInt(int64(len(applied)), 0, "Up reported applied migrations")
	e.tablePresent("half_done", false)
	e.eqInt(e.count("existing", ""), 0, "rows the failed migration inserted into an existing table")
	e.eqInt(e.migrationRows(), 0, "peng_migrations rows")

	st, err := p.Status(e.ctx)
	e.must(err, "Status after failed Up")
	if len(st) == 1 {
		e.check(!st[0].Applied, "Status: failed migration shown as applied")
	} else {
		e.r.Errorf("Status returned %d entries, want 1", len(st))
	}
}

// When a later migration fails, earlier ones in the same Up stay
// applied; fixing the file lets the next Up apply just that one.
func caseLaterFailureKeepsEarlier(e *env) {
	e.writeMigration(v1, "first_ok",
		"CREATE TABLE first_ok (id INTEGER PRIMARY KEY);\nINSERT INTO first_ok (id) VALUES (1), (2);\n",
		"DROP TABLE first_ok;\n")
	e.writeMigration(v2, "second_bad",
		"INSERT INTO first_ok (id) VALUES (3);\n"+failAtRuntime("second_bad"),
		"DROP TABLE second_bad;\n")
	p := e.open(nil)
	applied, err := p.Up(e.ctx)
	e.mustFail(err, "Up with a second migration that fails at runtime")
	e.eqStrings(migVersions(applied), []string{v1}, "Up returned applied")
	e.tablePresent("first_ok", true)
	e.eqInt(e.count("first_ok", ""), 2, "first_ok rows (v1's kept, v2's rolled back)")
	e.tablePresent("second_bad", false)
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")
	e.check(e.migrationRecorded(v1), "v1 not recorded")

	e.writeMigration(v2, "second_bad", "CREATE TABLE second_bad (id INTEGER PRIMARY KEY);\n", "DROP TABLE second_bad;\n")
	applied, err = p.Up(e.ctx)
	e.must(err, "Up after fixing v2")
	e.eqStrings(migVersions(applied), []string{v2}, "Up after fix applied")
	e.tablePresent("second_bad", true)
	e.eqInt(e.migrationRows(), 2, "peng_migrations rows after fix")
}

// A pending migration older than the applied head is rejected by
// default, before any pending migration (even a newer one) is applied;
// Status and Drift report it.
func caseOutOfOrderRejected(e *env) {
	e.writeMigration(v2, "applied_head", "CREATE TABLE head (id INTEGER PRIMARY KEY);\n", "DROP TABLE head;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	e.writeMigration(v1, "late_branch", "CREATE TABLE late_branch (id INTEGER PRIMARY KEY);\n", "DROP TABLE late_branch;\n")
	e.writeMigration(v3, "newer", "CREATE TABLE newer (id INTEGER PRIMARY KEY);\n", "DROP TABLE newer;\n")
	applied, err := p.Up(e.ctx)
	e.mustFail(err, "Up with an out-of-order pending migration")
	e.eqInt(int64(len(applied)), 0, "Up applied migrations despite rejection")
	e.tablePresent("late_branch", false)
	e.tablePresent("newer", false)
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	byV := statusByVersion(st)
	e.check(byV[v1].OutOfOrder && !byV[v1].Applied, "Status: v1 should be pending and out of order, got %+v", byV[v1])
	e.check(!byV[v3].OutOfOrder && !byV[v3].Applied, "Status: v3 should be pending and in order, got %+v", byV[v3])

	rep, err := p.Drift(e.ctx)
	e.must(err, "Drift")
	found := false
	for _, is := range rep.Issues {
		if is.Kind == peng.DriftOutOfOrder && is.Version == v1 {
			found = true
		}
	}
	e.check(found, "Drift did not report v1 as out of order: %+v", rep.Issues)
}

// A down migration that fails at runtime (after deleting rows,
// dropping the table and creating another) leaves the migration
// applied, its table and rows in place, and nothing of the down's own.
func caseFailingDownKeepsApplied(e *env) {
	e.writeMigration(v1, "sticky",
		"CREATE TABLE sticky (id INTEGER PRIMARY KEY);\nINSERT INTO sticky (id) VALUES (7);\n",
		"DELETE FROM sticky;\nDROP TABLE sticky;\n"+failAtRuntime("down_scratch"))
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")

	m, err := p.Down(e.ctx)
	e.mustFail(err, "Down with a failing down migration")
	e.check(m == nil, "failed Down reported reverting %+v", m)
	e.tablePresent("sticky", true)
	e.eqInt(e.count("sticky", "id = 7"), 1, "sticky's original row after the failed Down")
	e.eqInt(e.count("sticky", ""), 1, "sticky rows after the failed Down")
	e.tablePresent("down_scratch", false)
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	if len(st) == 1 {
		e.check(st[0].Applied, "Status: migration should still be applied after a failed Down")
	} else {
		e.r.Errorf("Status returned %d entries, want 1", len(st))
	}
}

// An up migration with no SQL (only comments/blank lines) is an error,
// not a silently recorded no-op.
func caseEmptyMigrationRejected(e *env) {
	e.writeMigration(v1, "empty", "-- nothing here yet\n\n", "SELECT 1;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.mustFail(err, "Up with an empty migration")
	e.eqInt(e.migrationRows(), 0, "peng_migrations rows")
}

// migrationAtomicityCase proves the migration's SQL and its
// bookkeeping row commit together; the mutant test requires it to
// catch a Provider that commits them separately.
const migrationAtomicityCase = "migration_bookkeeping_failure_rolls_back_user_sql"

// fixedAppliedAt is a portable timestamp literal for bookkeeping rows a
// fixture writes itself.
const fixedAppliedAt = "2026-01-01 00:00:00+00:00"

// When the migration's SQL succeeds but recording it fails, the SQL is
// rolled back too. The migration forces the failure portably: it
// inserts its own peng_migrations row, so peng's bookkeeping insert
// hits the primary key.
func caseMigrationBookkeepingAtomic(e *env) {
	e.writeMigration(v1, "first_ok", "CREATE TABLE first_ok (id INTEGER PRIMARY KEY);\n", "DROP TABLE first_ok;\n")
	e.writeMigration(v2, "self_recording",
		"CREATE TABLE atomic_user (id INTEGER PRIMARY KEY);\n"+
			"INSERT INTO atomic_user (id) VALUES (1);\n"+
			"INSERT INTO first_ok (id) VALUES (42);\n"+
			"INSERT INTO peng_migrations (version, name, applied_at, duration_ms, checksum) "+
			"VALUES ('"+v2+"', 'self_recording', '"+fixedAppliedAt+"', 0, '');\n",
		"DROP TABLE atomic_user;\n")
	p := e.open(nil)
	applied, err := p.Up(e.ctx)
	e.mustFail(err, "Up where recording the migration fails")
	e.eqStrings(migVersions(applied), []string{v1}, "Up returned applied")
	e.tablePresent("atomic_user", false)
	e.eqInt(e.count("first_ok", "id = 42"), 0, "row the unrecorded migration inserted into an earlier table")
	e.check(!e.migrationRecorded(v2), "v2 has a bookkeeping row although it failed")
	e.check(e.migrationRecorded(v1), "v1 not recorded")
	e.eqInt(e.migrationRows(), 1, "peng_migrations rows")

	st, err := p.Status(e.ctx)
	e.must(err, "Status")
	byV := statusByVersion(st)
	e.check(byV[v1].Applied && !byV[v2].Applied, "Status: want v1 applied and v2 pending, got %+v", st)
}

// storedTime truncates to the second: the precision every dialect
// stores applied_at with.
func storedTime(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// waitNextSecond makes timestamps taken after it fall in a later second
// than any taken before it.
func waitNextSecond() { time.Sleep(1100 * time.Millisecond) }

// applied_at round-trips through storage: a fresh Provider (after the
// first is closed) reads the same times, in apply order.
func caseMigrationAppliedAtRoundTrips(e *env) {
	e.writeMigration(v1, "create_alpha", "CREATE TABLE alpha (id INTEGER PRIMARY KEY);\n", "DROP TABLE alpha;\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "first Up")
	waitNextSecond()
	e.writeMigration(v2, "create_beta", "CREATE TABLE beta (id INTEGER PRIMARY KEY);\n", "DROP TABLE beta;\n")
	_, err = p.Up(e.ctx)
	e.must(err, "second Up")

	first, err := p.Status(e.ctx)
	e.must(err, "Status")
	p.Close()
	second, err := e.open(nil).Status(e.ctx)
	e.must(err, "Status from a fresh Provider")
	if len(first) != 2 || len(second) != 2 {
		e.r.Fatalf("Status entries: first read %d, second read %d, want 2", len(first), len(second))
		return
	}
	for i := range first {
		e.recentTime(first[i].AppliedAt, "AppliedAt of "+first[i].Migration.Version)
		a, b := storedTime(first[i].AppliedAt), storedTime(second[i].AppliedAt)
		e.check(a.Equal(b), "%s AppliedAt: %s, then %s from a fresh Provider", first[i].Migration.Version, a, b)
	}
	e.check(storedTime(second[0].AppliedAt).Before(storedTime(second[1].AppliedAt)),
		"AppliedAt order: v1 %s is not before v2 %s (applied over a second later)", second[0].AppliedAt, second[1].AppliedAt)
}
