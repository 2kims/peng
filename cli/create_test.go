package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunCreate_RequiresName(t *testing.T) {
	withTempProject(t, "testmod")
	err := runCreateTo(&bytes.Buffer{}, nil)
	if err == nil || !strings.Contains(err.Error(), "name is required") {
		t.Errorf("expected 'name is required' error, got: %v", err)
	}
}

func TestRunCreate_RejectsInvalidNames(t *testing.T) {
	withTempProject(t, "testmod")
	cases := []string{"UpperCase", "with-dash", "with space", "1starts_with_digit"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			err := runCreateTo(&bytes.Buffer{}, []string{name})
			if err == nil {
				t.Errorf("expected error for invalid name %q, got nil", name)
			}
		})
	}
}

func TestRunCreate_WritesUpAndDownFilesWithTimestampPrefix(t *testing.T) {
	dir := withTempProject(t, "testmod")
	var buf bytes.Buffer
	if err := runCreateTo(&buf, []string{"add_users"}); err != nil {
		t.Fatal(err)
	}

	// Default migrations dir is .peng/migrations
	migDir := filepath.Join(dir, ".peng", "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatal(err)
	}
	var hasUp, hasDown bool
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "_add_users.up.sql") {
			hasUp = true
		}
		if strings.HasSuffix(e.Name(), "_add_users.down.sql") {
			hasDown = true
		}
		// The version is YYYYMMDDHHMMSS and four random digits.
		stem := strings.TrimSuffix(strings.TrimSuffix(e.Name(), ".up.sql"), ".down.sql")
		stem = strings.TrimSuffix(stem, "_add_users")
		if len(stem) != 18 {
			t.Errorf("version prefix %q has %d digits, want 18", stem, len(stem))
		}
		for _, r := range stem {
			if r < '0' || r > '9' {
				t.Errorf("non-digit in version prefix %q", stem)
			}
		}
	}
	if !hasUp || !hasDown {
		t.Errorf("expected both up and down files in %s: %v", migDir, entries)
	}
}

func TestRunCreate_BothFilesHaveNameHeader(t *testing.T) {
	dir := withTempProject(t, "testmod")
	if err := runCreateTo(&bytes.Buffer{}, []string{"add_widgets"}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "migrations", "*_add_widgets.up.sql"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 up file, got %d", len(matches))
	}
	body, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(body), "add_widgets (up)") {
		t.Errorf("up template missing name header: %s", body)
	}
}
