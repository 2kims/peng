//go:build pengoracle

package corpus

import (
	"encoding/base64"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// VectorKinds are the vector kinds of contract section 7, in the order
// runners use them.
var VectorKinds = []string{"filename", "checksum", "applied_at", "empty", "validator", "directive", "dsn", "fk_encode", "collect"}

// Corpus is a loaded, schema-checked corpus.
type Corpus struct {
	Dir       string
	Vectors   map[string][]VectorCase // by kind, in file then case order
	Scenarios []Scenario              // sorted by id
}

// VectorCase is one case of a vector file.
type VectorCase struct {
	Kind     string
	File     string // path relative to the corpus directory
	ID       string
	Platform string
	Request  map[string]any
	Expect   map[string]any
	Setup    []map[string]any
}

// Scenario is one scenario file.
type Scenario struct {
	File     string
	ID       string
	Platform string
	DSN      string
	Dir      string
	Steps    []map[string]any
}

// Load reads every vector and scenario file under dir, validates each
// against corpus/schema and checks what the schemas cannot: the
// directory matches the kind, ids are unique, scenario file names are
// their ids, base64 fields decode.
func Load(dir string) (*Corpus, error) {
	vs, err := loadSchema(filepath.Join(dir, "schema", "vectors.schema.json"))
	if err != nil {
		return nil, err
	}
	ss, err := loadSchema(filepath.Join(dir, "schema", "scenario.schema.json"))
	if err != nil {
		return nil, err
	}
	c := &Corpus{Dir: dir, Vectors: map[string][]VectorCase{}}

	for _, kind := range VectorKinds {
		files, err := jsonFiles(filepath.Join(dir, "vectors", kind))
		if err != nil {
			return nil, err
		}
		seen := map[string]string{}
		for _, f := range files {
			rel := path.Join("vectors", kind, f)
			doc, err := readDoc(filepath.Join(dir, filepath.FromSlash(rel)), vs)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", rel, err)
			}
			if doc["kind"] != kind {
				return nil, fmt.Errorf("%s: kind %v in directory %s", rel, doc["kind"], kind)
			}
			for _, raw := range doc["cases"].([]any) {
				cm := raw.(map[string]any)
				vc := VectorCase{
					Kind:     kind,
					File:     rel,
					ID:       cm["id"].(string),
					Platform: platformOf(cm),
					Request:  cm["request"].(map[string]any),
					Expect:   cm["expect"].(map[string]any),
				}
				if s, ok := cm["setup"].([]any); ok {
					for _, st := range s {
						vc.Setup = append(vc.Setup, st.(map[string]any))
					}
				}
				if prev, dup := seen[vc.ID]; dup {
					return nil, fmt.Errorf("%s: case id %q already used in %s", rel, vc.ID, prev)
				}
				seen[vc.ID] = rel
				if err := checkB64(vc.Request); err != nil {
					return nil, fmt.Errorf("%s: case %s: %w", rel, vc.ID, err)
				}
				for _, st := range vc.Setup {
					if err := checkB64(st); err != nil {
						return nil, fmt.Errorf("%s: case %s: %w", rel, vc.ID, err)
					}
				}
				c.Vectors[kind] = append(c.Vectors[kind], vc)
			}
		}
	}

	files, err := jsonFiles(filepath.Join(dir, "scenarios"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		rel := path.Join("scenarios", f)
		doc, err := readDoc(filepath.Join(dir, filepath.FromSlash(rel)), ss)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		sc := Scenario{
			File:     rel,
			ID:       doc["id"].(string),
			Platform: platformOf(doc),
			DSN:      "sqlite:db/app.db",
			Dir:      "m",
		}
		if sc.ID+".json" != f {
			return nil, fmt.Errorf("%s: scenario id %q does not match its file name", rel, sc.ID)
		}
		if s, ok := doc["dsn"].(string); ok {
			sc.DSN = s
		}
		if s, ok := doc["dir"].(string); ok {
			sc.Dir = s
		}
		for _, st := range doc["steps"].([]any) {
			m := st.(map[string]any)
			if err := checkB64(m); err != nil {
				return nil, fmt.Errorf("%s: %w", rel, err)
			}
			if q, ok := m["query_int"].(map[string]any); ok {
				if err := checkB64(q); err != nil {
					return nil, fmt.Errorf("%s: %w", rel, err)
				}
			}
			sc.Steps = append(sc.Steps, m)
		}
		c.Scenarios = append(c.Scenarios, sc)
	}
	sort.Slice(c.Scenarios, func(i, j int) bool { return c.Scenarios[i].ID < c.Scenarios[j].ID })
	return c, nil
}

func loadSchema(p string) (*Schema, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	s, err := CompileSchema(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return s, nil
}

func readDoc(p string, s *Schema) (map[string]any, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	v, err := Decode(data)
	if err != nil {
		return nil, err
	}
	if err := s.Validate(v); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return v.(map[string]any), nil
}

// jsonFiles lists the *.json files directly in dir, sorted; a missing
// directory has none. Any other file is an error, so a misnamed case
// file is not silently ignored.
func jsonFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			return nil, fmt.Errorf("%s: unexpected entry %s (want only *.json files)", dir, e.Name())
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

func platformOf(m map[string]any) string {
	if p, ok := m["platform"].(string); ok {
		return p
	}
	return "any"
}

// checkB64 checks that every field of m whose name ends in _b64 is
// standard padded base64, recursing into arrays of objects (fk_encode
// values).
func checkB64(m map[string]any) error {
	for k, v := range m {
		switch x := v.(type) {
		case string:
			if strings.HasSuffix(k, "_b64") {
				if _, err := base64.StdEncoding.Strict().DecodeString(x); err != nil {
					return fmt.Errorf("%s: bad base64: %w", k, err)
				}
			}
		case []any:
			for _, e := range x {
				if em, ok := e.(map[string]any); ok {
					if err := checkB64(em); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// RunsOn reports whether a case for platform runs on goos.
func RunsOn(platform, goos string) bool {
	switch platform {
	case "unix":
		return goos != "windows"
	case "windows":
		return goos == "windows"
	}
	return true
}

func mustB64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err) // checked by Load
	}
	return b
}
