//go:build pengoracle

package difftest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/2kims/peng/sqlite"
)

// TestLockholder_Holds: the lockholder takes the Go engine's lock,
// says "held", keeps everyone else out for its duration, then releases
// it and exits 0.
func TestLockholder_Holds(t *testing.T) {
	bin := lockholderBin(t)
	db := filepath.Join(t.TempDir(), "sub", "app.db")

	cmd, err := StartLockholder(context.Background(), bin, db, 1500)
	if err != nil {
		t.Fatal(err)
	}
	held := time.Now()
	if _, err := os.Stat(sqlite.LockPath(db)); err != nil {
		t.Fatalf("no sidecar while held: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	if l, err := sqlite.AcquireLock(ctx, db); err == nil {
		_ = l.Release()
		cancel()
		t.Fatal("acquired the lock while the lockholder held it")
	}
	cancel()

	// Blocks until the holder releases, well after it said "held".
	l, err := sqlite.AcquireLock(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(held); waited < time.Second {
		t.Errorf("acquired after %v; the holder should have kept it for 1.5s", waited)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("lockholder exited with %v", err)
	}

	// While another process holds the lock the holder waits; bad
	// arguments are a usage error.
	l, err = sqlite.AcquireLock(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	waiting := exec.Command(bin, db, "0")
	out := make(chan []byte, 1)
	go func() { b, _ := waiting.Output(); out <- b }()
	select {
	case b := <-out:
		t.Fatalf("lockholder took a held lock: %q", b)
	case <-time.After(400 * time.Millisecond):
	}
	_ = l.Release()
	select {
	case b := <-out:
		if string(b) != "held\n" {
			t.Fatalf("lockholder printed %q after the lock was released", b)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("lockholder never took the released lock")
	}

	for _, args := range [][]string{{}, {db}, {db, "x"}, {db, "-1"}} {
		err := exec.Command(bin, args...).Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Errorf("lockholder %q: %v, want exit 2", args, err)
		}
	}
}
