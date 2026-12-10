//go:build pengoracle

package difftest

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
)

var (
	flagSeed      = flag.Uint64("difftest.seed", DefaultSeed, "seed of the generated sequences (printed on failure)")
	flagSequences = flag.Int("difftest.sequences", 0, "number of generated sequences (0: each test's default, SelfCheckSequences or GoVsRustSequences)")
)

// DefaultSeed is the generated sequences' fixed seed.
const DefaultSeed uint64 = 20261210

// Seed is the seed of this run (-difftest.seed).
func Seed() uint64 { return *flagSeed }

// Default generated-sequence counts. The oracle-against-oracle self-check
// keeps the default -race run of the package within a few minutes; the
// Go-versus-Rust run uses the full count. -difftest.sequences overrides
// both (CI can pass a larger budget).
const (
	SelfCheckSequences = 30
	GoVsRustSequences  = 200
)

// SequenceCount is the number of generated sequences of this run: the
// -difftest.sequences flag, or def when it is unset.
func SequenceCount(def int) int {
	if *flagSequences > 0 {
		return *flagSequences
	}
	return def
}

// GenerateSequences returns n generated cases for seed. Case i depends
// only on (seed, i), so one failing case is reproduced with the same
// seed whatever n is.
func GenerateSequences(seed uint64, n int) []*Case {
	out := make([]*Case, n)
	for i := range out {
		out[i] = GenerateSequence(seed, i)
	}
	return out
}

// DescribeGenerated is the failure context of a generated case.
func DescribeGenerated(c *Case) string {
	var seed uint64
	var i int
	if _, err := fmt.Sscanf(c.ID, "gen/%d/%d", &seed, &i); err != nil {
		return ""
	}
	return fmt.Sprintf(" (generated: -difftest.seed=%d, sequence %d; rerun with -run 'TestDiff_SelfCheck/generated/gen/%d/%d$' -args -difftest.seed=%d)", seed, i, seed, i, seed)
}

// Action kinds of the generator, recorded per case for the coverage
// check in TestDiff_GeneratedSequences_SelfCheck.
const (
	ActAddUp       = "add_up"
	ActStatus      = "status_drift"
	ActDownUp      = "down_up_cycle"
	ActFailAt      = "failure_at_statement"
	ActEdit        = "edit_applied"
	ActDelete      = "delete_files"
	ActDeleteDown  = "delete_down_file"
	ActOutOfOrder  = "out_of_order"
	ActDirective   = "directive_variant"
	ActOrphan      = "orphan_out_of_band"
	ActNewOrphan   = "fk_off_new_orphan"
	ActValidator   = "validator_reject"
	ActEmpty       = "empty_migration"
	ActDuplicate   = "duplicate_version"
	ActConcurrent  = "concurrent_up"
	ActOutOfBand   = "out_of_band_data"
	ActVersionTrap = "lexicographic_version"
)

type gmig struct {
	ver, name string
	up, down  string
	applied   bool
	bad       bool     // expected to fail; removed or fixed after its up
	tables    []string // tables it creates
	child     *fkChild // FK child table it creates
}

type fkChild struct{ table, parent string }

type gen struct {
	r       *rand.Rand
	c       *Case
	style   int
	next    int
	migs    []*gmig
	tableN  int
	actions map[string]int
	used    map[string]bool
}

// GenerateSequence returns generated case i of seed.
func GenerateSequence(seed uint64, i int) *Case {
	c, _ := generate(seed, i)
	return c
}

// GeneratedActions returns how often each action kind occurs in
// generated case i of seed.
func GeneratedActions(seed uint64, i int) map[string]int {
	_, acts := generate(seed, i)
	return acts
}

func generate(seed uint64, i int) (*Case, map[string]int) {
	g := &gen{
		r:       rand.New(rand.NewPCG(seed, uint64(i))),
		c:       &Case{ID: fmt.Sprintf("gen/%d/%d", seed, i)},
		actions: map[string]int{},
		used:    map[string]bool{},
	}
	g.style = g.r.IntN(3)
	g.next = 1
	switch g.r.IntN(4) {
	case 0:
		g.c.DSN = "sqlite:db/app.db"
	case 1:
		g.c.DSN = "file:data/main.sqlite3"
	case 2:
		g.c.DSN = "app.db"
	default:
		g.c.DSN = "sqlite3://db/app.db?_txlock=immediate"
	}
	if g.r.IntN(3) == 0 {
		g.c.Dir = "migrations"
	}
	g.addUp(1 + g.r.IntN(3))
	n := 5 + g.r.IntN(10)
	for k := 0; k < n; k++ {
		g.action()
	}
	g.op("status")
	g.op("drift")
	return g.c, g.actions
}
func (g *gen) action() {
	weights := []struct {
		w  int
		fn func()
	}{
		{6, func() { g.addUp(1 + g.r.IntN(3)) }},
		{3, g.statusDrift},
		{3, g.downUp},
		{3, g.failAt},
		{2, g.edit},
		{2, g.deleteFiles},
		{1, g.deleteDown},
		{2, g.outOfOrder},
		{3, g.directive},
		{2, g.orphan},
		{1, g.newOrphan},
		{2, g.validator},
		{1, g.empty},
		{1, g.duplicate},
		{1, g.concurrent},
		{2, g.outOfBand},
	}
	total := 0
	for _, w := range weights {
		total += w.w
	}
	k := g.r.IntN(total)
	for _, w := range weights {
		if k < w.w {
			w.fn()
			return
		}
		k -= w.w
	}
}

func (g *gen) note(act string) {
	g.actions[act]++
}

func (g *gen) dir() string { return g.c.EffectiveDir() }

func (g *gen) op(op string) {
	g.c.Steps = append(g.c.Steps, Step{Op: op})
}

func (g *gen) write(path, body string) {
	g.c.Steps = append(g.c.Steps, Step{Op: "write", Path: path, BodyB64: b64(body)})
}

func (g *gen) del(path string) {
	g.c.Steps = append(g.c.Steps, Step{Op: "delete", Path: path})
}

func (g *gen) upPath(m *gmig) string   { return g.dir() + "/" + m.ver + "_" + m.name + ".up.sql" }
func (g *gen) downPath(m *gmig) string { return g.dir() + "/" + m.ver + "_" + m.name + ".down.sql" }

// newVersion returns the next version in this sequence's style:
// 14-digit timestamps, small integers (so "10" < "9"), or mixed widths.
func (g *gen) newVersion() string {
	for {
		var v string
		switch g.style {
		case 0:
			v = fmt.Sprintf("2026%010d", g.next*100+g.r.IntN(50))
		case 1:
			v = fmt.Sprint(g.next)
		default:
			v = fmt.Sprintf("%0*d", 1+g.r.IntN(3), g.next)
		}
		g.next++
		if !g.used[v] {
			g.used[v] = true
			if g.style != 0 && len(v) > 1 {
				g.note(ActVersionTrap)
			}
			return v
		}
	}
}

func (g *gen) name() string {
	words := []string{"users", "orders", "add_index", "Rebuild", "x", "a_b_c", "fk2", "Init", "data_0"}
	return words[g.r.IntN(len(words))]
}

func (g *gen) addMig(m *gmig) {
	g.migs = append(g.migs, m)
	g.write(g.upPath(m), m.up)
	g.write(g.downPath(m), m.down)
}

func (g *gen) removeMig(m *gmig) {
	g.del(g.upPath(m))
	g.del(g.downPath(m))
	for i, x := range g.migs {
		if x == m {
			g.migs = append(g.migs[:i], g.migs[i+1:]...)
			break
		}
	}
}

// sorted returns the migrations on disk in version (byte) order.
func (g *gen) sorted() []*gmig {
	out := append([]*gmig(nil), g.migs...)
	sort.Slice(out, func(i, j int) bool { return out[i].ver < out[j].ver })
	return out
}

func (g *gen) head() string {
	h := ""
	for _, m := range g.migs {
		if m.applied && m.ver > h {
			h = m.ver
		}
	}
	return h
}

// markUp updates the model after an up with the default policy.
func (g *gen) markUp(warn bool) {
	head := g.head()
	if !warn {
		for _, m := range g.migs {
			if !m.applied && m.ver < head {
				return
			}
		}
	}
	for _, m := range g.sorted() {
		if m.applied {
			continue
		}
		if m.bad {
			return
		}
		m.applied = true
	}
}

func (g *gen) hasOutOfOrder() bool {
	head := g.head()
	for _, m := range g.migs {
		if !m.applied && m.ver < head {
			return true
		}
	}
	return false
}

func (g *gen) liveTables() []string {
	var out []string
	for _, m := range g.sorted() {
		if m.applied {
			out = append(out, m.tables...)
		}
	}
	return out
}

func (g *gen) liveChildren() []*fkChild {
	var out []*fkChild
	for _, m := range g.sorted() {
		if m.applied && m.child != nil {
			out = append(out, m.child)
		}
	}
	return out
}

func (g *gen) value() string {
	switch g.r.IntN(12) {
	case 0:
		return "NULL"
	case 1:
		return fmt.Sprint(g.r.IntN(1000) - 500)
	case 2:
		return "9223372036854775807"
	case 3:
		return []string{"0.5", "-1.25", "1e300", "3.0", "1e-7", "100.0"}[g.r.IntN(6)]
	case 4:
		return []string{"'abc'", "'héllo wörld'", "'42'", "''", "'it''s'", "'0042'", "' 42'", "'1e3'"}[g.r.IntN(8)]
	case 5:
		return []string{"x'00ff10'", "x''", "X'DEADBEEF'"}[g.r.IntN(3)]
	case 6:
		return "json('{\"k\": [1, 2.5, null]}')"
	case 7:
		return "sqrt(2.0)"
	case 8:
		return "'2024-02-29 12:00:00'"
	case 9:
		return "char(0x1F600)"
	case 10:
		return "printf('%.3f', 2.0/3)"
	default:
		return fmt.Sprint(g.r.Int64())
	}
}

func (g *gen) affinity() string {
	return []string{"INTEGER", "REAL", "TEXT", "BLOB", "NUMERIC", "", "VARCHAR(10)", "DATETIME", "BOOLEAN"}[g.r.IntN(9)]
}

// tableMig builds a migration creating one table with random columns,
// typed rows and sometimes an index, a view, a trigger or an FTS
// table.
func (g *gen) tableMig() *gmig {
	g.tableN++
	t := fmt.Sprintf("t%d", g.tableN)
	m := &gmig{ver: g.newVersion(), name: g.name(), tables: []string{t}}
	var up, down strings.Builder
	ncol := 1 + g.r.IntN(3)
	cols := make([]string, ncol)
	defs := make([]string, ncol)
	for i := range cols {
		cols[i] = fmt.Sprintf("c%d", i)
		defs[i] = strings.TrimSpace(cols[i] + " " + g.affinity())
	}
	suffix := ""
	pk := "id INTEGER PRIMARY KEY"
	switch g.r.IntN(6) {
	case 0:
		pk = "id INTEGER PRIMARY KEY AUTOINCREMENT"
	case 1:
		pk = "id INTEGER NOT NULL PRIMARY KEY"
		suffix = " WITHOUT ROWID"
	case 2:
		defs = append(defs, "g TEXT GENERATED ALWAYS AS (typeof(c0) || ':' || c0) VIRTUAL")
	}
	fmt.Fprintf(&up, "CREATE TABLE %s (%s, %s)%s;\n", t, pk, strings.Join(defs, ", "), suffix)
	nrows := g.r.IntN(4)
	for k := 0; k < nrows; k++ {
		vals := make([]string, ncol)
		for i := range vals {
			vals[i] = g.value()
		}
		fmt.Fprintf(&up, "INSERT INTO %s (id, %s) VALUES (%d, %s);\n", t, strings.Join(cols, ", "), k+1, strings.Join(vals, ", "))
	}
	switch g.r.IntN(5) {
	case 0:
		fmt.Fprintf(&up, "CREATE INDEX %s_c0 ON %s (c0);\n", t, t)
	case 1:
		fmt.Fprintf(&up, "CREATE VIEW %s_v AS SELECT id, typeof(c0) AS ty FROM %s;\n", t, t)
		fmt.Fprintf(&down, "DROP VIEW %s_v;\n", t)
	case 2:
		fmt.Fprintf(&up, "CREATE TABLE %s_log (n INTEGER);\n"+
			"CREATE TRIGGER %s_ai AFTER INSERT ON %s BEGIN\n"+
			"  INSERT INTO %s_log VALUES (CASE WHEN new.id > 1 THEN new.id ELSE -1 END);\n"+
			"  UPDATE %s_log SET n = n + 0 WHERE n IS NULL;\n"+
			"END;\n"+
			"INSERT INTO %s (id) VALUES (100);\n", t, t, t, t, t, t)
		fmt.Fprintf(&down, "DROP TABLE %s_log;\n", t)
	case 3:
		fmt.Fprintf(&up, "CREATE VIRTUAL TABLE %s_fts USING fts5(body);\nINSERT INTO %s_fts (body) VALUES ('hello world'), ('peng migrations');\n", t, t)
		fmt.Fprintf(&down, "DROP TABLE %s_fts;\n", t)
	}
	fmt.Fprintf(&down, "DROP TABLE %s;\n", t)
	if g.r.IntN(4) == 0 {
		m.up = "-- " + t + ": generated\n\n" + up.String()
	} else {
		m.up = up.String()
	}
	m.down = down.String()
	return m
}

// childMig builds a migration creating an FK child of a live table.
func (g *gen) childMig() *gmig {
	live := g.liveTables()
	if len(live) == 0 {
		return g.tableMig()
	}
	parent := live[g.r.IntN(len(live))]
	g.tableN++
	t := fmt.Sprintf("c%d", g.tableN)
	m := &gmig{ver: g.newVersion(), name: "child", tables: []string{t}, child: &fkChild{table: t, parent: parent}}
	m.up = fmt.Sprintf("CREATE TABLE %s (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES %s (id), note TEXT);\n"+
		"INSERT INTO %s (pid, note) SELECT id, 'from ' || id FROM %s ORDER BY id LIMIT 2;\n", t, parent, t, parent)
	m.down = fmt.Sprintf("DROP TABLE %s;\n", t)
	return m
}

func (g *gen) alterMig() *gmig {
	live := g.liveTables()
	if len(live) == 0 {
		return g.tableMig()
	}
	t := live[g.r.IntN(len(live))]
	m := &gmig{ver: g.newVersion(), name: "alter"}
	col := fmt.Sprintf("extra%d", g.next)
	m.up = fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s TEXT DEFAULT 'd';\nUPDATE %s SET %s = 'set' WHERE id = 1;\n", t, col, t, col)
	m.down = fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;\n", t, col)
	if strings.HasPrefix(t, "t") && g.r.IntN(2) == 0 {
		// Adding then dropping a column of a table that has a view or a
		// generated column can fail; both engines must agree.
		m.down = fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO gone_%s;\n", t, col, col)
	}
	return m
}

func (g *gen) randomMig() *gmig {
	switch g.r.IntN(6) {
	case 0, 1, 2:
		return g.tableMig()
	case 3:
		return g.childMig()
	case 4:
		return g.alterMig()
	default:
		return &gmig{ver: g.newVersion(), name: "noop", up: "SELECT 1;\n", down: "SELECT 1;\n"}
	}
}

func (g *gen) up(warn bool) {
	// With small integer versions "10" sorts before "9", so a pending
	// migration is often out of order; apply such a state with warn half
	// of the time so the sequence goes on.
	if !warn && g.hasOutOfOrder() && g.r.IntN(2) == 0 {
		warn = true
	}
	s := Step{Op: "up"}
	if warn {
		s.OutOfOrder = "warn"
	} else if g.r.IntN(4) == 0 {
		s.OutOfOrder = "error"
	}
	g.c.Steps = append(g.c.Steps, s)
	g.markUp(warn)
}

func (g *gen) addUp(n int) {
	g.note(ActAddUp)
	for k := 0; k < n; k++ {
		g.addMig(g.randomMig())
	}
	g.up(false)
}

func (g *gen) statusDrift() {
	g.note(ActStatus)
	g.op("status")
	g.op("drift")
}

func (g *gen) downUp() {
	g.note(ActDownUp)
	n := 1 + g.r.IntN(3)
	for k := 0; k < n; k++ {
		g.op("down")
		s := g.sorted()
		for i := len(s) - 1; i >= 0; i-- {
			if s[i].applied {
				s[i].applied = false
				break
			}
		}
	}
	g.op("status")
	if g.r.IntN(3) > 0 {
		g.up(true)
	}
}

// failAt adds a migration whose statement k fails, runs up, then fixes
// or removes it.
func (g *gen) failAt() {
	g.note(ActFailAt)
	g.tableN++
	t := fmt.Sprintf("f%d", g.tableN)
	k := g.r.IntN(4)
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TABLE %s (id INTEGER PRIMARY KEY, v);\n", t)
	for i := 0; i < k; i++ {
		fmt.Fprintf(&b, "INSERT INTO %s (v) VALUES (%s);\n", t, g.value())
	}
	good := b.String()
	failing := []string{
		"INSERT INTO no_such_table VALUES (1);\n",
		"SELECT no_such_function(1);\n",
		fmt.Sprintf("INSERT INTO %s (id) VALUES (1), (1);\n", t),
		fmt.Sprintf("CREATE TABLE %s (x);\n", t),
		"CREATE TABL broken (x);\n",
		fmt.Sprintf("INSERT INTO %s (id) VALUES ('not an integer');\n", t),
		"SELECT * FROM missing_view; -- trailing comment\n",
	}[g.r.IntN(7)]
	m := &gmig{ver: g.newVersion(), name: "fails", up: good + failing, down: fmt.Sprintf("DROP TABLE %s;\n", t), bad: true}
	if g.r.IntN(4) == 0 {
		// Fail on the way down instead.
		m.up, m.down, m.bad = good, "DROP TABLE no_such_table_down;\n", false
		m.tables = []string{t}
		g.addMig(m)
		g.up(false)
		g.op("down")
		g.write(g.downPath(m), fmt.Sprintf("DROP TABLE %s;\n", t))
		return
	}
	g.addMig(m)
	g.up(false)
	if g.r.IntN(2) == 0 {
		g.op("status")
	}
	if g.r.IntN(2) == 0 {
		g.removeMig(m)
	} else {
		m.up, m.bad, m.tables = good, false, []string{t}
		g.write(g.upPath(m), m.up)
		g.up(false)
	}
}

func (g *gen) pickApplied() *gmig {
	var applied []*gmig
	for _, m := range g.sorted() {
		if m.applied {
			applied = append(applied, m)
		}
	}
	if len(applied) == 0 {
		return nil
	}
	return applied[g.r.IntN(len(applied))]
}

func (g *gen) edit() {
	m := g.pickApplied()
	if m == nil {
		g.addUp(1)
		return
	}
	g.note(ActEdit)
	old := m.up
	edited := []string{m.up + "\n-- edited\n", strings.Replace(m.up, "\n", "\r\n", 1), " " + m.up, "\ufeff" + m.up}[g.r.IntN(4)]
	g.write(g.upPath(m), edited)
	g.statusDrift()
	if g.r.IntN(2) == 0 {
		g.write(g.upPath(m), old)
		g.op("drift")
	} else {
		m.up = edited
	}
}

func (g *gen) deleteFiles() {
	m := g.pickApplied()
	if m == nil {
		g.addUp(1)
		return
	}
	g.note(ActDelete)
	g.del(g.upPath(m))
	g.del(g.downPath(m))
	g.statusDrift()
	g.op("down")
	if g.r.IntN(3) == 0 {
		g.up(false)
	}
	g.write(g.upPath(m), m.up)
	g.write(g.downPath(m), m.down)
	g.op("status")
	// The down above reverted m only if it was the last applied and
	// still had its files; it had none, so the model is unchanged.
}

func (g *gen) deleteDown() {
	if len(g.migs) == 0 {
		g.addUp(1)
		return
	}
	g.note(ActDeleteDown)
	m := g.migs[g.r.IntN(len(g.migs))]
	if g.r.IntN(2) == 0 {
		g.del(g.downPath(m))
	} else {
		g.del(g.upPath(m))
	}
	g.c.Steps = append(g.c.Steps, Step{Op: "up"})
	g.op("status")
	g.write(g.upPath(m), m.up)
	g.write(g.downPath(m), m.down)
	// The up failed collection, so it applied nothing: the model is
	// unchanged (no markUp).
}

func (g *gen) outOfOrder() {
	head := g.head()
	if head == "" {
		g.addUp(1)
		return
	}
	g.note(ActOutOfOrder)
	v := "0" + head
	for g.used[v] {
		v = "0" + v
	}
	g.used[v] = true
	m := &gmig{ver: v, name: "late", up: "SELECT 1;\n", down: "SELECT 1;\n"}
	if g.r.IntN(2) == 0 {
		m.up, m.down = fmt.Sprintf("CREATE TABLE late_%s (x);\n", v), fmt.Sprintf("DROP TABLE late_%s;\n", v)
		m.tables = []string{"late_" + v}
	}
	g.addMig(m)
	g.statusDrift()
	g.c.Steps = append(g.c.Steps, Step{Op: "up"})
	if g.r.IntN(2) == 0 {
		g.up(true)
		g.op("status")
	} else {
		g.removeMig(m)
	}
}

// directive adds an FK-off rebuild of a live child table under one of
// the directive's spellings, or a bad directive.
func (g *gen) directive() {
	children := g.liveChildren()
	if len(children) == 0 {
		g.addMig(g.childMig())
		g.up(false)
		return
	}
	g.note(ActDirective)
	ch := children[g.r.IntN(len(children))]
	rebuild := fmt.Sprintf("CREATE TABLE %[1]s_new (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES %[2]s (id), note TEXT, extra TEXT);\n"+
		"INSERT INTO %[1]s_new (id, pid, note) SELECT id, pid, note FROM %[1]s;\n"+
		"DROP TABLE %[1]s;\n"+
		"ALTER TABLE %[1]s_new RENAME TO %[1]s;\n", ch.table, ch.parent)
	heads := []struct {
		head string
		bad  bool
	}{
		{"-- peng:foreign_keys off\n", false},
		{"-- PENG:FOREIGN_KEYS OFF\n", false},
		{"--peng:foreign_keys off\n", false},
		{"\ufeff-- peng:foreign_keys off\n", false},
		{"\n\n   -- peng:foreign_keys   off   \n", false},
		{"-- peng:foreign_keys on\n", false},
		{"-- peng:foreign_keys off please\n", false},
		{"-- peng:foreign_keys maybe\n", true},
		{"SELECT 1;\n-- peng:foreign_keys off\n", true},
		{"-- peng:foreign_keys on\n-- peng:foreign_keys off\n", true},
	}
	h := heads[g.r.IntN(len(heads))]
	m := &gmig{ver: g.newVersion(), name: "rebuild", up: h.head + rebuild, down: "SELECT 1;\n", bad: h.bad}
	if g.r.IntN(3) == 0 {
		m.down = "-- peng:foreign_keys off\n" + fmt.Sprintf("CREATE TABLE %[1]s_old (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES %[2]s (id), note TEXT);\n"+
			"INSERT INTO %[1]s_old SELECT id, pid, note FROM %[1]s;\nDROP TABLE %[1]s;\nALTER TABLE %[1]s_old RENAME TO %[1]s;\n", ch.table, ch.parent)
	}
	g.addMig(m)
	g.up(false)
	if h.bad {
		g.removeMig(m)
	} else if g.r.IntN(2) == 0 {
		g.op("down")
		g.up(false)
	}
}

// orphan plants an orphan row out of band, then runs an FK-off rebuild
// that keeps it (accepted: not new).
func (g *gen) orphan() {
	children := g.liveChildren()
	if len(children) == 0 {
		g.addMig(g.childMig())
		g.up(false)
		return
	}
	g.note(ActOrphan)
	ch := children[g.r.IntN(len(children))]
	orphan := []string{"424242", "'424242'", "4.5", "'zz'", "x'ab'"}[g.r.IntN(5)]
	g.c.Steps = append(g.c.Steps, Step{Op: "exec_sql", SQLB64: b64(fmt.Sprintf(
		"PRAGMA foreign_keys = OFF;\nINSERT INTO %s (pid, note) VALUES (%s, 'orphan');\nPRAGMA foreign_keys = ON;\n", ch.table, orphan))})
	g.directive()
}

// newOrphan runs an FK-off migration that adds a new orphan: it must be
// rolled back with fk_violation.
func (g *gen) newOrphan() {
	children := g.liveChildren()
	if len(children) == 0 {
		g.addMig(g.childMig())
		g.up(false)
		return
	}
	g.note(ActNewOrphan)
	ch := children[g.r.IntN(len(children))]
	var b strings.Builder
	b.WriteString("-- peng:foreign_keys off\n")
	n := 1 + g.r.IntN(7)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "INSERT INTO %s (pid, note) VALUES (%d, 'new orphan');\n", ch.table, 900000+g.r.IntN(3))
	}
	m := &gmig{ver: g.newVersion(), name: "orphan", up: b.String(), down: "SELECT 1;\n", bad: true}
	g.addMig(m)
	g.up(false)
	g.removeMig(m)
}

func (g *gen) validator() {
	g.note(ActValidator)
	bodies := []string{
		"CREATE TABLE v1 (x);\nCOMMIT;\n",
		"BEGIN;\nCREATE TABLE v2 (x);\n",
		"VACUUM;\n",
		"PRAGMA journal_mode = WAL;\n",
		"PRAGMA main.foreign_keys = OFF;\n",
		"PRAGMA defer_foreign_keys = OFF;\n",
		"ATTACH DATABASE 'other.db' AS other;\n",
		"\ufeffCOMMIT;\n",
		"SELECT 'unterminated;\n",
		"CREATE TABLE v3 (x);\n/* comment */ SAVEPOINT s1;\n",
		"CREATE TRIGGER tv AFTER INSERT ON missing BEGIN SELECT CASE WHEN 1 THEN 2 END; END;\nROLLBACK;\n",
		"PRAGMA \"writable_schema\" = 1;\n",
		"SELECT x'0g';\n",
	}
	body := bodies[g.r.IntN(len(bodies))]
	m := &gmig{ver: g.newVersion(), name: "rejected", up: body, down: "SELECT 1;\n", bad: true}
	if g.r.IntN(4) == 0 {
		m.up, m.down, m.bad = "SELECT 1;\n", body, false
		g.addMig(m)
		g.up(false)
		g.op("down")
		g.removeMig(m)
		m.applied = false
		// The rejected down left m applied with no files: an orphan.
		return
	}
	g.addMig(m)
	g.up(false)
	g.removeMig(m)
}

func (g *gen) empty() {
	g.note(ActEmpty)
	body := []string{"", "\n\n", "-- nothing\n  -- here\n", "   \t\n"}[g.r.IntN(4)]
	m := &gmig{ver: g.newVersion(), name: "empty", up: body, down: "SELECT 1;\n", bad: true}
	g.addMig(m)
	g.up(false)
	g.removeMig(m)
}

func (g *gen) duplicate() {
	if len(g.migs) == 0 {
		g.addUp(1)
		return
	}
	g.note(ActDuplicate)
	other := g.migs[g.r.IntN(len(g.migs))]
	m := &gmig{ver: other.ver, name: other.name + "_dup", up: "SELECT 1;\n", down: "SELECT 1;\n", bad: true}
	g.addMig(m)
	g.up(false)
	g.op("status")
	g.removeMig(m)
}

func (g *gen) concurrent() {
	g.note(ActConcurrent)
	for k := 0; k < 2; k++ {
		g.addMig(g.randomMig())
	}
	g.c.Steps = append(g.c.Steps, Step{Op: "concurrent_up", N: 3})
	g.markUp(false)
}

func (g *gen) outOfBand() {
	live := g.liveTables()
	if len(live) == 0 {
		g.addUp(1)
		return
	}
	g.note(ActOutOfBand)
	t := live[g.r.IntN(len(live))]
	g.c.Steps = append(g.c.Steps, Step{Op: "exec_sql", SQLB64: b64(fmt.Sprintf("UPDATE %s SET id = id WHERE id = 1;\nPRAGMA user_version = %d;\n", t, g.r.IntN(5)))})
}
