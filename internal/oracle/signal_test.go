//go:build pengoracle && unix

package oracle

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	oracleOnce sync.Once
	oracleBin  string
	oracleErr  error
	oracleOut  []byte
	oracleDir  string
)

// TestMain removes the pengoracle that oracleBinary built.
func TestMain(m *testing.M) {
	code := m.Run()
	if oracleDir != "" {
		_ = os.RemoveAll(oracleDir)
	}
	os.Exit(code)
}

// oracleBinary builds the pengoracle command once per test process.
func oracleBinary(t *testing.T) string {
	t.Helper()
	oracleOnce.Do(func() {
		goBin, err := exec.LookPath("go")
		if err != nil {
			oracleErr = err
			return
		}
		dir, err := os.MkdirTemp("", "pengoracle-sig-")
		if err != nil {
			oracleErr = err
			return
		}
		oracleDir = dir
		oracleBin = filepath.Join(dir, "pengoracle")
		cmd := exec.Command(goBin, "build", "-tags", "pengoracle", "-o", oracleBin,
			"github.com/2kims/peng/internal/tools/pengoracle")
		oracleOut, oracleErr = cmd.CombinedOutput()
	})
	if oracleErr != nil {
		t.Fatalf("build pengoracle: %v\n%s", oracleErr, oracleOut)
	}
	return oracleBin
}

// SIGINT, SIGTERM and SIGHUP each cancel a running `up` (contract
// section 1): one JSON object with category cancelled, exit status 1,
// nothing applied and no journal left behind. peng-migrate's
// sigterm_cancels_a_running_migration is the Rust twin.
func TestRun_StopSignalsCancelARunningUp(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) { testSignalCancelsUp(t, sig) })
	}
}

func testSignalCancelsUp(t *testing.T, sig syscall.Signal) {
	bin := oracleBinary(t)
	root := t.TempDir()
	m := filepath.Join(root, "m")
	if err := os.Mkdir(m, 0o755); err != nil {
		t.Fatal(err)
	}
	up := "-- peng:foreign_keys off\nCREATE TABLE t (x);\n" +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 300000000) INSERT INTO t SELECT i FROM c;\n"
	if err := os.WriteFile(filepath.Join(m, "1_a.up.sql"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m, "1_a.down.sql"), []byte("DROP TABLE t;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(root, "db", "app.db-journal")
	cmd := exec.Command(bin, "up", "--dsn", "sqlite:db/app.db", "--dir", "m", "--base-dir", root)
	cmd.Dir = root
	var stdout strings.Builder
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(journal); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pengoracle exited early: %v\n%s", err, stdout.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the migration never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("pengoracle kept running after %v", sig)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != ExitFail {
		t.Fatalf("exit: %v, want status %d\n%s", err, ExitFail, stdout.String())
	}
	line, ok := strings.CutSuffix(stdout.String(), "\n")
	if !ok || strings.Contains(line, "\n") {
		t.Fatalf("stdout is not one line: %q", stdout.String())
	}
	var got struct {
		OK      bool              `json:"ok"`
		Applied []json.RawMessage `json:"applied"`
		Error   struct {
			Category string `json:"category"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("%v: %s", err, line)
	}
	if got.OK || got.Error.Category != "cancelled" || len(got.Applied) != 0 {
		t.Fatalf("want a cancelled failure with nothing applied: %s", line)
	}
	if _, err := os.Stat(journal); err == nil {
		t.Fatal("the journal was left behind")
	}
}

// A stop signal ignored at start must not cancel the run: signal.Notify
// would un-ignore it, so Run leaves it out. SIGHUP under `nohup`; SIGINT
// for a script's background job. SIGTERM still cancels. peng-migrate's
// nohup_keeps_sighup_ignored and an_ignored_sigint_stays_ignored are the
// Rust twins.
func TestRun_IgnoredStopSignalsStayIgnored(t *testing.T) {
	for _, tc := range []struct {
		name     string
		launcher []string
		sig      syscall.Signal
	}{
		{"nohup", []string{"nohup"}, syscall.SIGHUP},
		{"sh-trap-int", []string{"sh", "-c", `trap '' INT; exec "$0" "$@"`}, syscall.SIGINT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := exec.LookPath(tc.launcher[0]); err != nil {
				t.Skipf("no %s", tc.launcher[0])
			}
			testIgnoredSignalStaysIgnored(t, tc.launcher, tc.sig)
		})
	}
}

func testIgnoredSignalStaysIgnored(t *testing.T, launcher []string, sig syscall.Signal) {
	bin := oracleBinary(t)
	root := t.TempDir()
	m := filepath.Join(root, "m")
	if err := os.Mkdir(m, 0o755); err != nil {
		t.Fatal(err)
	}
	up := "-- peng:foreign_keys off\nCREATE TABLE t (x);\n" +
		"WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 300000000) INSERT INTO t SELECT i FROM c;\n"
	if err := os.WriteFile(filepath.Join(m, "1_a.up.sql"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m, "1_a.down.sql"), []byte("DROP TABLE t;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(root, "db", "app.db-journal")
	args := append(append(append([]string{}, launcher[1:]...), bin), "up", "--dsn", "sqlite:db/app.db", "--dir", "m", "--base-dir", root)
	cmd := exec.Command(launcher[0], args...)
	cmd.Dir = root
	var stdout strings.Builder
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(journal); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("pengoracle exited early: %v\n%s", err, stdout.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the migration never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("%v, ignored at start, stopped the run: %v\n%s", sig, err, stdout.String())
	case <-time.After(time.Second):
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("pengoracle kept running after SIGTERM")
	}
	if !strings.Contains(stdout.String(), `"category":"cancelled"`) {
		t.Fatalf("want a cancelled result after SIGTERM: %v\n%s", err, stdout.String())
	}
}
