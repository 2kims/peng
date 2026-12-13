//go:build pengoracle

package oracle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOracle_SchemaValidatorRejects(t *testing.T) {
	s := loadSchema(t)
	valid := `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"validation","message":"m","line":2}}`
	if err := s.ValidateJSON([]byte(valid)); err != nil {
		t.Fatalf("valid document rejected: %v", err)
	}
	bad := map[string]string{
		"wrong type":       `{"schema":1,"command":"up","ok":"no","applied":[]}`,
		"missing required": `{"schema":1,"command":"up","ok":true}`,
		"extra key":        `{"schema":1,"command":"up","ok":true,"applied":[],"extra":1}`,
		"bad enum":         `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"oops","message":"m"}}`,
		"bad pattern":      `{"schema":1,"command":"status","ok":true,"migrations":[{"version":"1","name":"a","applied":false,"applied_checksum":"","current_checksum":"XYZ"}]}`,
		"if/then":          `{"schema":1,"command":"down","ok":false,"reverted":null}`,
		"if/else":          `{"schema":1,"command":"down","ok":true,"reverted":null,"error":{"category":"sql","message":"m"}}`,
		"minimum":          `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"validation","message":"m","line":0}}`,
		"const":            `{"schema":2,"command":"version","ok":true}`,
		"maxItems":         `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"fk_violation","message":"m","violations":[` + strings.Repeat(`{"table":"t","columns":"c","values":"(1)","parent":"p","new_rows":1},`, 5) + `{"table":"t","columns":"c","values":"(1)","parent":"p","new_rows":1}]}}`,
		"items":            `{"schema":1,"command":"up","ok":true,"applied":[{"version":1,"name":"a"}]}`,
		"integer":          `{"schema":1,"command":"drift","ok":true,"issues":[],"count":1.5}`,
		"usage branch":     `{"schema":1,"command":"x","ok":false,"error":{"category":"sql","message":"m"}}`,
		"new_rows 0":       `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"fk_violation","message":"m","violations":[{"table":"t","columns":"c","values":"(1)","parent":"p","new_rows":0}]}}`,
		"existing_rows -1": `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"fk_violation","message":"m","violations":[{"table":"t","columns":"c","values":"(1)","parent":"p","new_rows":0,"existing_rows":-1}]}}`,
	}
	// off-strict: new_rows may be 0 when existing_rows is present.
	strict := `{"schema":1,"command":"up","ok":false,"applied":[],"error":{"category":"fk_violation","message":"m","file":"f","more":0,"violations":[{"table":"t","columns":"c","values":"(1)","parent":"p","new_rows":0,"existing_rows":1}]}}`
	if err := s.ValidateJSON([]byte(strict)); err != nil {
		t.Fatalf("off-strict violation rejected: %v", err)
	}
	for name, doc := range bad {
		if err := s.ValidateJSON([]byte(doc)); err == nil {
			t.Errorf("%s: accepted %s", name, doc)
		}
	}

	// The corpus schema's keywords: oneOf, minItems, min/maxProperties.
	cs := loadCorpusSchema(t, "scenario.schema.json")
	okScenario := `{"id":"a","steps":[{"op":"assert","table_exists":"t"}]}`
	if err := cs.ValidateJSON([]byte(okScenario)); err != nil {
		t.Fatalf("valid scenario rejected: %v", err)
	}
	for name, doc := range map[string]string{
		"minItems":      `{"id":"a","steps":[]}`,
		"oneOf none":    `{"id":"a","steps":[{"op":"nope"}]}`,
		"minProperties": `{"id":"a","steps":[{"op":"assert"}]}`,
		"maxProperties": `{"id":"a","steps":[{"op":"assert","table_exists":"t","table_absent":"u"}]}`,
		"pattern":       `{"id":"A","steps":[{"op":"assert","table_exists":"t"}]}`,
	} {
		if err := cs.ValidateJSON([]byte(doc)); err == nil {
			t.Errorf("scenario %s: accepted %s", name, doc)
		}
	}

	// Unknown keywords and unsupported forms do not compile.
	for _, doc := range []string{
		`{"type":"object","format":"email"}`,
		`{"properties":{"a":{"minLength":1}}}`,
		`{"$ref":"#/definitions/x"}`,
		`{"$ref":"#/$defs/missing","$defs":{}}`,
		`{"additionalProperties":{"type":"string"}}`,
		`{"pattern":"("}`,
		`{"type":"thing"}`,
	} {
		if _, err := CompileSchema([]byte(doc)); err == nil {
			t.Errorf("schema compiled: %s", doc)
		}
	}
}

func loadCorpusSchema(t *testing.T, name string) *Schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "corpus", "schema", name))
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileSchema(data)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// TestOracle_CorpusSchemas compiles every corpus schema and validates
// the corpus files that exist (vectors/<kind>/*.json, scenarios/*.json).
func TestOracle_CorpusSchemas(t *testing.T) {
	schemas, err := filepath.Glob(filepath.Join("..", "..", "corpus", "schema", "*.schema.json"))
	if err != nil || len(schemas) == 0 {
		t.Fatalf("no corpus schemas (%v)", err)
	}
	for _, f := range schemas {
		loadCorpusSchema(t, filepath.Base(f))
	}
	vs := loadCorpusSchema(t, "vectors.schema.json")
	ss := loadCorpusSchema(t, "scenario.schema.json")
	check := func(s *Schema, pattern string) {
		files, err := filepath.Glob(filepath.Join("..", "..", "corpus", pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ValidateJSON(data); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
	}
	check(vs, filepath.Join("vectors", "*", "*.json"))
	check(ss, filepath.Join("scenarios", "*.json"))
}
