package gindog

// Schema is the dialect-agnostic structural model of a database used
// by `gindog schema viz` and by gindog-viz over the JSON wire
// protocol. Each dialect implements its own SchemaModel(ctx) method
// returning this shape.
//
// Phase 0 populates Tables, ForeignKeys. Views, Functions, Enums,
// and per-Index detail can be filled in later — gindog-viz tolerates
// empty slices.
type Schema struct {
	// Version of the wire format. Bumped on breaking shape changes;
	// additive fields keep the same version.
	Version int `json:"version"`
	// Dialect identifies the engine (postgres, sqlite, ...).
	Dialect string `json:"dialect"`

	Tables      []Table      `json:"tables"`
	Views       []View       `json:"views,omitempty"`
	Functions   []Function   `json:"functions,omitempty"`
	Enums       []Enum       `json:"enums,omitempty"`
	ForeignKeys []ForeignKey `json:"foreign_keys"`
}

// SchemaWireVersion is the current Schema.Version emitted by gindog.
// gindog-viz checks this and errors if it's higher than what it knows.
const SchemaWireVersion = 1

// Table is one base table.
type Table struct {
	Schema     string   `json:"schema"`
	Name       string   `json:"name"`
	Columns    []Column `json:"columns"`
	PrimaryKey []string `json:"primary_key,omitempty"`
	Indexes    []Index  `json:"indexes,omitempty"`
	Comment    string   `json:"comment,omitempty"`
}

// Qualified returns "schema.name" — handy for diagram labels and
// foreign-key references.
func (t Table) Qualified() string {
	if t.Schema == "" {
		return t.Name
	}
	return t.Schema + "." + t.Name
}

// Column is one column of a table or view.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Default  string `json:"default,omitempty"`
	IsPK     bool   `json:"is_pk,omitempty"`
	Comment  string `json:"comment,omitempty"`
}

// Index is a non-PK index. PRIMARY KEY constraints are reported via
// Table.PrimaryKey, not duplicated here.
type Index struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Unique  bool     `json:"unique,omitempty"`
	Method  string   `json:"method,omitempty"` // e.g. "btree", "gin"
}

// View is a stored view definition.
type View struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

// Function is a stored function or procedure.
type Function struct {
	Schema string  `json:"schema"`
	Name   string  `json:"name"`
	Args   []FnArg `json:"args,omitempty"`
	// Signature is the raw argument list as the engine displays it
	// (e.g. "order_id bigint, currency text DEFAULT 'USD'") — used
	// when Args isn't populated structurally. Display-only.
	Signature string `json:"signature,omitempty"`
	Returns   string `json:"returns,omitempty"` // empty for procedures
	Body      string `json:"body,omitempty"`
}

// FnArg is one parameter of a function.
type FnArg struct {
	Name string `json:"name,omitempty"`
	Type string `json:"type"`
}

// Enum is an enum type.
type Enum struct {
	Schema string   `json:"schema"`
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

// ForeignKey is one referential constraint.
type ForeignKey struct {
	Name        string   `json:"name"`
	FromTable   string   `json:"from_table"` // qualified: "schema.name"
	FromColumns []string `json:"from_columns"`
	ToTable     string   `json:"to_table"` // qualified
	ToColumns   []string `json:"to_columns"`
	OnDelete    string   `json:"on_delete,omitempty"` // CASCADE / SET NULL / NO ACTION / RESTRICT
	OnUpdate    string   `json:"on_update,omitempty"`
}
