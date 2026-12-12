//go:build pengoracle

package corpus

import (
	"path/filepath"
	"testing"
)

// The scenario schema accepts the adopt op (corpus/README.md) and only
// its fields.
func TestScenarioSchemaAdopt(t *testing.T) {
	dir, err := filepath.Abs(filepath.Join("..", "..", "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	ss, err := loadSchema(filepath.Join(dir, "schema", "scenario.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, good := range []string{
		`{"id": "s", "steps": [{"op": "adopt", "from_user_version": true, "expect": {"ok": true}}]}`,
		`{"id": "s", "steps": [{"op": "adopt", "through": "0003", "expect": {"ok": true}}]}`,
		`{"id": "s", "steps": [{"op": "adopt", "expect": {"ok": false}}]}`,
	} {
		if err := ss.Validate(mustDecode(t, good)); err != nil {
			t.Errorf("valid scenario rejected: %s: %v", good, err)
		}
	}
	for _, bad := range []string{
		`{"id": "s", "steps": [{"op": "adopt", "from_user_version": false, "expect": {}}]}`,
		`{"id": "s", "steps": [{"op": "adopt", "through": 3, "expect": {}}]}`,
		`{"id": "s", "steps": [{"op": "adopt", "out_of_order": "warn", "expect": {}}]}`,
		`{"id": "s", "steps": [{"op": "adopt", "through": "1"}]}`,
	} {
		if err := ss.Validate(mustDecode(t, bad)); err == nil {
			t.Errorf("invalid scenario accepted: %s", bad)
		}
	}
}
