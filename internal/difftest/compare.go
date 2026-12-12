//go:build pengoracle

package difftest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The surfaces the harness compares (plan 5.1).
const (
	SurfaceJSON        = "json"
	SurfaceBookkeeping = "bookkeeping"
	SurfaceSchema      = "schema"
	SurfaceHeader      = "header"
	SurfaceData        = "data"
	SurfaceFKState     = "fk_state"
	SurfaceFiles       = "files"
	SurfaceProcess     = "process"
	SurfaceAssert      = "assert"
)

// Absent stands for a value one side does not have.
const Absent = "<absent>"

// Difference is one compared value that differs between the sides, or
// a contract invariant one side violates.
type Difference struct {
	Case    string
	Step    int // index of the step; len(steps) for the final state; -1 for the probe
	Op      string
	Surface string
	// Path locates the value: a JSON path such as error.message or
	// applied[0].name for json; a surface-specific path otherwise.
	Path string
	// A and B are the two sides' values: strings as they are, other
	// JSON values in canonical form, Absent when missing.
	A, B string
}

func (d Difference) String() string {
	where := fmt.Sprintf("step %d (%s)", d.Step, d.Op)
	if d.Step == -1 {
		where = "probe"
	}
	return fmt.Sprintf("%s %s %s %s:\n    A: %s\n    B: %s", d.Case, where, d.Surface, d.Path, clip(d.A), clip(d.B))
}

func clip(s string) string {
	if len(s) > 600 {
		return s[:600] + "…"
	}
	return s
}

// canonical renders a value as compact JSON with sorted keys.
func canonical(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("<%v>", err)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func leaf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return canonical(v)
}

// diffValues walks two JSON-like values and reports every leaf that
// differs.
func diffValues(path string, a, b any, aOK, bOK bool, emit func(path, a, b string)) {
	if !aOK || !bOK {
		if aOK == bOK {
			return
		}
		av, bv := Absent, Absent
		if aOK {
			av = leaf(a)
		}
		if bOK {
			bv = leaf(b)
		}
		emit(path, av, bv)
		return
	}
	am, aIsMap := a.(map[string]any)
	bm, bIsMap := b.(map[string]any)
	if aIsMap && bIsMap {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			av, aok := am[k]
			bv, bok := bm[k]
			diffValues(joinPath(path, k), av, bv, aok, bok, emit)
		}
		return
	}
	as, aIsList := a.([]any)
	bs, bIsList := b.([]any)
	if aIsList && bIsList {
		n := max(len(as), len(bs))
		for i := 0; i < n; i++ {
			var av, bv any
			aok, bok := i < len(as), i < len(bs)
			if aok {
				av = as[i]
			}
			if bok {
				bv = bs[i]
			}
			diffValues(fmt.Sprintf("%s[%d]", path, i), av, bv, aok, bok, emit)
		}
		return
	}
	if canonical(a) != canonical(b) {
		emit(path, leaf(a), leaf(b))
	}
}

func joinPath(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// toJSONValue turns Go structures into the generic JSON form diffValues
// walks.
func toJSONValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("<%v>", err)
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out
}

// Compare reports every difference between two traces of the same case.
func Compare(c *Case, a, b *Trace) []Difference {
	var diffs []Difference
	seen := map[string]bool{}
	add := func(step int, op, surface string) func(path, av, bv string) {
		return func(path, av, bv string) {
			// A difference that persists through later snapshots is
			// reported once, at the first step that shows it.
			key := surface + "\x00" + path + "\x00" + av + "\x00" + bv
			if surface != SurfaceJSON && surface != SurfaceProcess && surface != SurfaceAssert && seen[key] {
				return
			}
			seen[key] = true
			diffs = append(diffs, Difference{Case: c.ID, Step: step, Op: op, Surface: surface, Path: path, A: av, B: bv})
		}
	}
	n := max(len(a.Steps), len(b.Steps))
	for i := 0; i < n; i++ {
		if i >= len(a.Steps) || i >= len(b.Steps) {
			add(i, "", SurfaceProcess)("steps", fmt.Sprint(len(a.Steps)), fmt.Sprint(len(b.Steps)))
			break
		}
		sa, sb := &a.Steps[i], &b.Steps[i]
		compareStep(i, sa, sb, a, b, add)
	}
	final := len(c.Steps)
	compareSnapshots(a.Final, b.Final, a.Roots, b.Roots, func(surface string) func(path, av, bv string) {
		return add(final, "final", surface)
	})
	if a.Probe != nil || b.Probe != nil {
		emit := add(-1, "probe", SurfaceFKState)
		var pa, pb ProbeResult
		if a.Probe != nil {
			pa = *a.Probe
		}
		if b.Probe != nil {
			pb = *b.Probe
		}
		diffValues("process", toJSONValue(pa.Process), toJSONValue(pb.Process), true, true, emit)
		diffValues("json", toJSONValue(pa.JSON), toJSONValue(pb.JSON), true, true, emit)
		diffValues("rows", toJSONValue(pa.Rows), toJSONValue(pb.Rows), true, true, emit)
		compareInvariants(pa.Invariants, pb.Invariants, emit)
	}
	return diffs
}

func compareStep(i int, sa, sb *StepResult, a, b *Trace, add func(int, string, string) func(string, string, string)) {
	op := sa.Op
	if sa.Process != nil || sb.Process != nil {
		diffValues("", toJSONValue(sa.Process), toJSONValue(sb.Process), true, true, add(i, op, SurfaceProcess))
		diffValues("", toJSONValue(sa.JSON), toJSONValue(sb.JSON), sa.JSON != nil, sb.JSON != nil, add(i, op, SurfaceJSON))
	}
	if sa.Assert != nil || sb.Assert != nil {
		diffValues("", toJSONValue(sa.Assert), toJSONValue(sb.Assert), true, true, add(i, op, SurfaceAssert))
	}
	// Invariants: the json.* ones belong to the JSON surface, files.*
	// to files, the rest to process.
	emitInv := func(path, av, bv string) {
		surface := SurfaceProcess
		switch {
		case strings.HasPrefix(path, "invariant/json."):
			surface = SurfaceJSON
		case strings.HasPrefix(path, "invariant/files."):
			surface = SurfaceFiles
		}
		add(i, op, surface)(path, av, bv)
	}
	compareInvariants(sa.Invariants, sb.Invariants, emitInv)
	// A snapshot on only one side is a difference, as for the final state.
	if sa.Snap != nil || sb.Snap != nil {
		compareSnapshots(sa.Snap, sb.Snap, a.Roots, b.Roots, func(surface string) func(string, string, string) {
			return add(i, op, surface)
		})
	}
}

// compareInvariants reports every invariant either side violates, even
// when both do: a violation shared by both engines is still a contract
// failure.
func compareInvariants(a, b map[string]string, emit func(path, av, bv string)) {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		av, aok := a[k]
		bv, bok := b[k]
		if !aok {
			av = Absent
		}
		if !bok {
			bv = Absent
		}
		emit("invariant/"+k, av, bv)
	}
}

// compareSnapshots compares two snapshots surface by surface.
func compareSnapshots(a, b *Snapshot, ra, rb Roots, add func(surface string) func(path, av, bv string)) {
	if a == nil || b == nil {
		if a != b {
			add(SurfaceFiles)("snapshot", fmt.Sprint(a != nil), fmt.Sprint(b != nil))
		}
		return
	}
	files := add(SurfaceFiles)
	if (a.DSNError == "") != (b.DSNError == "") {
		files("dsn", a.DSNError, b.DSNError)
	}
	if a.Exists != b.Exists {
		files("database.exists", fmt.Sprint(a.Exists), fmt.Sprint(b.Exists))
	}
	// Each side's message holds its own root: compare them with the
	// roots replaced, or two identical failures would differ.
	if ea, eb := ra.Replace(a.ReadError), rb.Replace(b.ReadError); ea != eb {
		add(SurfaceHeader)("database.read", ea, eb)
	}
	fa, fb := map[string]string{}, map[string]string{}
	for k, v := range a.Files {
		fa[k] = ra.Replace(v)
	}
	for k, v := range b.Files {
		fb[k] = rb.Replace(v)
	}
	compareStringMaps("files", fa, fb, files)

	header := add(SurfaceHeader)
	if a.Header != nil || b.Header != nil {
		compareStringMaps("header", a.Header, b.Header, header)
	}
	schema := add(SurfaceSchema)
	compareNested("sqlite_schema", a.Schema, b.Schema, schema)
	book := add(SurfaceBookkeeping)
	if (a.Bookkeeping == nil) != (b.Bookkeeping == nil) && a.Exists && b.Exists {
		book("peng_migrations", presence(a.Bookkeeping != nil), presence(b.Bookkeeping != nil))
	}
	compareNested("peng_migrations", a.Bookkeeping, b.Bookkeeping, book)
	data := add(SurfaceData)
	tables := map[string]bool{}
	for t := range a.Data {
		tables[t] = true
	}
	for t := range b.Data {
		tables[t] = true
	}
	sorted := make([]string, 0, len(tables))
	for t := range tables {
		sorted = append(sorted, t)
	}
	sort.Strings(sorted)
	for _, t := range sorted {
		rowsA, aok := a.Data[t]
		rowsB, bok := b.Data[t]
		p := "data[" + t + "]"
		if aok != bok {
			data(p, presence(aok), presence(bok))
			continue
		}
		if len(rowsA) != len(rowsB) {
			data(p+".count", fmt.Sprint(len(rowsA)), fmt.Sprint(len(rowsB)))
		}
		for i := 0; i < min(len(rowsA), len(rowsB)); i++ {
			if rowsA[i] != rowsB[i] {
				data(fmt.Sprintf("%s[%d]", p, i), rowsA[i], rowsB[i])
				break
			}
		}
	}
}

func presence(ok bool) string {
	if ok {
		return "present"
	}
	return Absent
}

func compareStringMaps(prefix string, a, b map[string]string, emit func(path, av, bv string)) {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		av, aok := a[k]
		bv, bok := b[k]
		if aok && bok && av == bv {
			continue
		}
		if !aok {
			av = Absent
		}
		if !bok {
			bv = Absent
		}
		emit(prefix+"["+k+"]", av, bv)
	}
}

func compareNested(prefix string, a, b map[string]map[string]string, emit func(path, av, bv string)) {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		av, aok := a[k]
		bv, bok := b[k]
		p := prefix + "[" + k + "]"
		if aok != bok {
			emit(p, rowString(av, aok), rowString(bv, bok))
			continue
		}
		compareStringMaps(p, av, bv, func(path, x, y string) {
			// compareStringMaps prefixes with "[col]"; render as .col.
			emit(p+"."+strings.TrimSuffix(strings.TrimPrefix(path, p+"["), "]"), x, y)
		})
	}
}

func rowString(m map[string]string, ok bool) string {
	if !ok {
		return Absent
	}
	return canonical(m)
}
