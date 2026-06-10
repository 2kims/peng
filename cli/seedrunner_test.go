package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/pg"
)

func TestFindSeedRunnerBinary_PrefersHostSuffixed(t *testing.T) {
	pengDir := t.TempDir()
	binDir := filepath.Join(pengDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hostName := peng.SeedRunnerBinName + "-" + runtime.GOOS + "-" + runtime.GOARCH
	hostPath := filepath.Join(binDir, hostName)
	plainPath := filepath.Join(binDir, peng.SeedRunnerBinName)
	if err := os.WriteFile(hostPath, []byte("fake-host"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plainPath, []byte("fake-plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := findSeedRunnerBinary(pengDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != hostPath {
		t.Errorf("got %q, want host-suffixed %q", got, hostPath)
	}
}

func TestFindSeedRunnerBinary_FallsBackToPlain(t *testing.T) {
	pengDir := t.TempDir()
	binDir := filepath.Join(pengDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(binDir, peng.SeedRunnerBinName)
	if err := os.WriteFile(plain, []byte("fake-plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := findSeedRunnerBinary(pengDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Errorf("got %q, want plain %q", got, plain)
	}
}

func TestFindSeedRunnerBinary_ErrorsWhenMissing(t *testing.T) {
	pengDir := t.TempDir()
	if _, err := findSeedRunnerBinary(pengDir); err == nil {
		t.Fatal("expected error when no binary exists")
	}
}

func TestSeedRunnerIsStale_TrueWhenBinaryMissing(t *testing.T) {
	pengDir := t.TempDir()
	seedsDir := filepath.Join(pengDir, "seeds")
	if err := os.MkdirAll(seedsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale, err := seedRunnerIsStale(pengDir, seedsDir)
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Error("missing binary should count as stale")
	}
}

func TestSeedRunnerIsStale_TrueWhenSeedNewerThanBinary(t *testing.T) {
	pengDir := t.TempDir()
	binDir := filepath.Join(pengDir, "bin")
	seedsDir := filepath.Join(pengDir, "seeds", "20260101120000_demo")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(seedsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(binDir, peng.SeedRunnerBinName)
	if err := os.WriteFile(bin, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Backdate the binary so the later-written seed is unambiguously newer.
	past := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(bin, past, past); err != nil {
		t.Fatal(err)
	}

	seedGo := filepath.Join(seedsDir, "seed.go")
	if err := os.WriteFile(seedGo, []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stale, err := seedRunnerIsStale(pengDir, filepath.Join(pengDir, "seeds"))
	if err != nil {
		t.Fatal(err)
	}
	if !stale {
		t.Error("seed source newer than binary should count as stale")
	}
}

func TestSeedRunnerIsStale_FalseWhenBinaryNewer(t *testing.T) {
	pengDir := t.TempDir()
	binDir := filepath.Join(pengDir, "bin")
	seedsDir := filepath.Join(pengDir, "seeds", "20260101120000_demo")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(seedsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	seedGo := filepath.Join(seedsDir, "seed.go")
	if err := os.WriteFile(seedGo, []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Backdate the source so the later-written binary is unambiguously newer.
	past := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(seedGo, past, past); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(binDir, peng.SeedRunnerBinName)
	if err := os.WriteFile(bin, []byte("fresh"), 0o755); err != nil {
		t.Fatal(err)
	}

	stale, err := seedRunnerIsStale(pengDir, filepath.Join(pengDir, "seeds"))
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Error("fresher binary should not count as stale")
	}
}

func TestExecSeedRunner_PassesDSNAndArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test relies on a /bin/sh script")
	}
	pengDir := t.TempDir()
	binDir := filepath.Join(pengDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Stub binary: writes its arg + DSN to a sentinel file, exits 0.
	sentinel := filepath.Join(pengDir, "seen.txt")
	script := "#!/bin/sh\necho \"$1 $PENG_DSN\" > " + sentinel + "\nexit 0\n"
	bin := filepath.Join(binDir, peng.SeedRunnerBinName)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	r, err := newExecSeedRunner(pengDir, "postgres://test-dsn")
	if err != nil {
		t.Fatal(err)
	}
	err = r.Run(context.Background(), pg.Seed{Name: "demo", Kind: pg.SeedGo})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	body, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if got != "--seed=demo postgres://test-dsn\n" {
		t.Errorf("subprocess saw %q, want %q", got, "--seed=demo postgres://test-dsn\n")
	}
}

// readFile is a test helper that reads a file or t.Fatals.
func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
