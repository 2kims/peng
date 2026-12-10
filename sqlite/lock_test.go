package sqlite

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// lockHelperEnv makes TestHelperProcess act as a second process that
// takes the lock on the database path in the variable's value.
const lockHelperEnv = "PENG_SQLITE_LOCK_HELPER_DB"

// TestHelperProcess is not a real test: TestLock_CrossProcessExclusion
// re-executes the test binary with -test.run=TestHelperProcess and
// lockHelperEnv set. The helper takes the lock, prints "locked", holds
// the lock until its stdin is closed, then exits without releasing it
// explicitly (the OS drops the lock with the process).
func TestHelperProcess(t *testing.T) {
	if dbPath := os.Getenv(lockHelperEnv); dbPath != "" {
		os.Exit(runLockHelper(dbPath))
	}
}

func runLockHelper(dbPath string) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := AcquireLock(ctx, dbPath); err != nil {
		fmt.Fprintln(os.Stderr, "helper: lock:", err)
		return 2
	}
	fmt.Println("locked")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

func TestLock_CrossProcessExclusion(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "app.db")

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), lockHelperEnv+"="+dbPath)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	// Our own pipe, not StdoutPipe: Wait runs concurrently with the
	// readiness read below, and must not close the pipe under it.
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = stdoutW
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = stdoutW.Close() // the helper has its copy; EOF once it exits
	// Wait from the start, so a helper that dies before it is ready is
	// noticed and never left as a zombie.
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		_ = stdoutR.Close()
	})

	// Readiness, with a deadline: a helper that hangs or exits without
	// printing fails the test instead of hanging it.
	type readResult struct {
		line string
		err  error
	}
	ready := make(chan readResult, 1)
	go func() {
		line, err := bufio.NewReader(stdoutR).ReadString('\n')
		ready <- readResult{line, err}
	}()
	select {
	case r := <-ready:
		if r.err != nil || strings.TrimSpace(r.line) != "locked" {
			t.Fatalf("helper did not report holding the lock: %q, %v", r.line, r.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("helper did not report holding the lock within 30s")
	}

	// While the helper holds it, this process cannot take the lock.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	l, err := AcquireLock(ctx, dbPath)
	cancel()
	if err == nil {
		_ = l.Release()
		t.Fatal("took the lock while another process held it")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked AcquireLock error = %v, want it to wrap context.DeadlineExceeded", err)
	}

	// A waiter blocked on the lock gets it once the helper exits.
	got := make(chan error, 1)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer waitCancel()
	var waiter *FileLock
	go func() {
		var err error
		waiter, err = AcquireLock(waitCtx, dbPath)
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("AcquireLock returned (%v) while the helper still held the lock", err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		if waitErr != nil {
			t.Fatalf("helper process: %v", waitErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("helper did not exit")
	}
	if err := <-got; err != nil {
		t.Fatalf("AcquireLock after the helper exited: %v", err)
	}
	if err := waiter.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	// Released: it can be taken again at once.
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	again, err := AcquireLock(ctx, dbPath)
	if err != nil {
		t.Fatalf("AcquireLock after Release: %v", err)
	}
	if err := again.Release(); err != nil {
		t.Fatal(err)
	}
	if err := again.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
}

func TestLock_SidecarPath(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "app.db")
	want := filepath.Join(dir, "data", "app.db.peng-lock")
	if got := LockPath(dbPath); got != want {
		t.Fatalf("LockPath = %q, want %q", got, want)
	}

	l, err := AcquireLock(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if l.Path() != want {
		t.Fatalf("FileLock.Path = %q, want %q", l.Path(), want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("sidecar not created: %v", err)
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("taking the lock touched the database file: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("sidecar removed on release (it must stay, so waiters lock the same file): %v", err)
	}

	// The Provider locks the sidecar of its own database: a writing
	// operation blocks while another holder has it, and creates it next
	// to the database.
	e := newTestEnv(t)
	p := e.provider()
	if p.Path() != e.path {
		t.Fatalf("Provider.Path = %q, want %q", p.Path(), e.path)
	}
	held, err := AcquireLock(context.Background(), e.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, err = p.Up(ctx)
	cancel()
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Up while %s is locked: err = %v, want a lock timeout", LockPath(e.path), err)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up after the lock was released: %v", err)
	}
	if _, err := os.Stat(e.path + LockSuffix); err != nil {
		t.Fatalf("sidecar next to the database: %v", err)
	}
}

func TestLock_ReleasedOnFailure(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "broken", "CREATE TABLE t (id INTEGER PRIMARY KEY);\nINSERT INTO t VALUES (1), (1);\n", "SELECT 1;\n")
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err == nil {
		t.Fatal("Up of a broken migration succeeded")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	l, err := AcquireLock(ctx, e.path)
	if err != nil {
		t.Fatalf("lock still held after a failed Up: %v", err)
	}
	_ = l.Release()
}
