package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// LockSuffix is appended to the database path to name the lock
// sidecar file (design decision D2).
const LockSuffix = ".peng-lock"

// lockRetryDelay is how often a blocked lock attempt retries.
const lockRetryDelay = 50 * time.Millisecond

// LockPath returns the sidecar file that serializes peng operations on
// the database at dbPath: "<dbPath>.peng-lock".
func LockPath(dbPath string) string { return dbPath + LockSuffix }

// FileLock is a held cross-process lock on a database's sidecar file.
//
// It is an OS file lock (flock(2) on Unix, LockFileEx on Windows), not
// a SQLite lock: the database itself stays writable by other
// connections while it is held. That lets a Go seed's subprocess write
// to the database while peng holds the lock across the seed run and
// its bookkeeping (design decision D2). The OS releases the lock if
// the process dies.
type FileLock struct {
	fl *flock.Flock
}

// AcquireLock blocks until it holds the lock for the database at
// dbPath, or ctx is done. The sidecar is next to the database's real
// file (see resolveDBPath), so every path that reaches the same
// database (a symlink, a symlinked directory) takes the same lock. It
// creates the sidecar file (and its directory) if needed; only
// operations that write to the database should take the lock. The
// sidecar is never removed: deleting it while another process waits
// on it would let two processes lock different files.
func AcquireLock(ctx context.Context, dbPath string) (*FileLock, error) {
	path := LockPath(resolveDBPath(dbPath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("peng/sqlite: create lock directory: %w", err)
	}
	fl := flock.New(path)
	ok, err := fl.TryLockContext(ctx, lockRetryDelay)
	if err != nil {
		_ = fl.Close()
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			return nil, fmt.Errorf("peng/sqlite: waiting for lock %s: %w", path, err)
		}
		return nil, fmt.Errorf("peng/sqlite: lock %s: %w", path, err)
	}
	if !ok {
		_ = fl.Close()
		return nil, fmt.Errorf("peng/sqlite: could not lock %s", path)
	}
	return &FileLock{fl: fl}, nil
}

// maxSymlinkHops bounds symlink resolution, as the OS does (ELOOP).
const maxSymlinkHops = 40

// resolveDBPath returns the database file's canonical path: symlinks
// resolved in the file name as well as in its directories. A symlink
// to a database that does not exist yet is followed too, so the lock
// taken while creating it is the one later opens share. When nothing
// can be resolved (the directory does not exist yet) dbPath is
// returned unchanged.
func resolveDBPath(dbPath string) string {
	p := filepath.Clean(dbPath)
	for range maxSymlinkHops {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		// A dangling symlink: follow it by hand.
		target, err := os.Readlink(p)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		p = filepath.Clean(target)
	}
	// The file does not exist: resolve its directory.
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

// Path returns the sidecar file's path.
func (l *FileLock) Path() string { return l.fl.Path() }

// Release unlocks and closes the sidecar file. Releasing twice is a
// no-op.
func (l *FileLock) Release() error {
	if l == nil || l.fl == nil {
		return nil
	}
	fl := l.fl
	l.fl = nil
	// Unlock also closes the file (flock's Close is the same call).
	return fl.Unlock()
}
