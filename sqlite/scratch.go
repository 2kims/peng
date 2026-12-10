package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/2kims/peng"
)

// ErrNotSupportedYet was returned by schema operations before the
// SQLite dialect implemented them.
//
// Deprecated: every schema operation is implemented now; nothing in
// this package returns it. It is kept for API compatibility.
var ErrNotSupportedYet = errors.New("not supported yet on sqlite")

var _ peng.Scratcher = (*Provider)(nil)

// scratchFilePattern names the temporary files WithScratch creates, so
// a leftover from a crashed run is easy to recognize.
const scratchFilePattern = "peng-scratch-*.db"

// scratchSiblingSuffixes are the files SQLite and peng may create next
// to a database file: the WAL and its shared-memory index, the
// rollback journal, and peng's lock sidecar.
var scratchSiblingSuffixes = []string{"-wal", "-shm", "-journal", LockSuffix}

// WithScratch implements peng.Scratcher (design decision D7). It
// creates a scratch database in a new temporary file in the OS temp
// directory (never next to the live database), calls fn with the
// scratch's normalized DSN, and removes the file and its -wal, -shm,
// -journal and lock siblings afterwards, even if fn fails or panics.
//
// The scratch starts as a copy of the live database at liveDSN, made
// with VACUUM INTO from a read-only connection: a consistent snapshot
// of schema, data and peng's bookkeeping, which also covers changes
// still in the live database's WAL. When the live database file does
// not exist, the scratch starts empty. The live database is never
// created or modified.
//
// SchemaPreview and SchemaPreviewModels use such a scratch as it is;
// SchemaDiff empties it first, since it needs a database with no
// migrations applied.
func (p *Provider) WithScratch(ctx context.Context, liveDSN string, fn func(scratchDSN string) error) (retErr error) {
	if fn == nil {
		return fmt.Errorf("peng/sqlite: WithScratch requires a callback")
	}
	live, err := NormalizeDSN(liveDSN, "")
	if err != nil {
		return fmt.Errorf("peng/sqlite: scratch database: live DSN: %w", err)
	}
	livePath, err := Path(live)
	if err != nil {
		return err
	}

	f, err := os.CreateTemp("", scratchFilePattern)
	if err != nil {
		return fmt.Errorf("peng/sqlite: create scratch database: %w", err)
	}
	tempName := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("peng/sqlite: create scratch database: %w", err)
	}
	scratch, err := NormalizeDSN(tempName, "")
	if err != nil {
		_ = os.Remove(tempName)
		return fmt.Errorf("peng/sqlite: scratch database: %w", err)
	}
	scratchPath, err := Path(scratch)
	if err != nil {
		_ = os.Remove(tempName)
		return err
	}

	// Remove the scratch on every path, a panic in fn included. A
	// removal failure is reported only when nothing else failed.
	defer func() {
		forgetScratch(scratchPath)
		if err := removeDatabaseFiles(scratchPath); err != nil && retErr == nil {
			retErr = fmt.Errorf("peng/sqlite: remove scratch database: %w", err)
		}
	}()

	if err := copyLiveDatabase(ctx, live, scratchPath); err != nil {
		return fmt.Errorf("peng/sqlite: copy %s to scratch database: %w", livePath, err)
	}
	rememberScratch(scratchPath, livePath)
	return fn(scratch)
}

// copyLiveDatabase copies the live database into dstPath with VACUUM
// INTO, from a read-only connection. dstPath must not exist or be an
// empty file (VACUUM INTO refuses anything else). When the live file
// does not exist, nothing is copied and dstPath is left as it is.
func copyLiveDatabase(ctx context.Context, live, dstPath string) error {
	db, err := openReadOnly(ctx, live)
	if err != nil {
		if errors.Is(err, ErrDatabaseNotFound) {
			return nil
		}
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dstPath); err != nil {
		return fmt.Errorf("vacuum into: %w", err)
	}
	return nil
}

// openReadOnly opens a normalized DSN in SQLite's read-only mode, so
// nothing done through the handle can create or change the file. A
// missing file is ErrDatabaseNotFound.
func openReadOnly(ctx context.Context, normalized string) (*sql.DB, error) {
	path, err := Path(normalized)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrDatabaseNotFound, path)
	}
	db, err := sql.Open(DriverName, withMode(normalized, "ro"))
	if err != nil {
		return nil, fmt.Errorf("peng/sqlite: open %s read-only: %w", path, err)
	}
	// One connection: VACUUM INTO and the dump queries run one at a
	// time, and a single handle is cheaper to tear down.
	db.SetMaxOpenConns(1)
	pingCtx, cancel := context.WithTimeout(ctx, BusyTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("peng/sqlite: open %s read-only: %w", path, err)
	}
	return db, nil
}

// removeDatabaseFiles removes a database file and its siblings
// (scratchSiblingSuffixes). Files that do not exist are not an error.
func removeDatabaseFiles(path string) error {
	var errs []error
	for _, p := range append([]string{path}, siblingPaths(path)...) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// emptyScratchFile turns a scratch database WithScratch made back into
// an empty database: the file is truncated to zero bytes (a valid,
// empty SQLite database) and its siblings are removed. No connection
// to it may be open.
func emptyScratchFile(path string) error {
	for _, p := range siblingPaths(path) {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Truncate(path, 0)
}

func siblingPaths(path string) []string {
	out := make([]string, len(scratchSiblingSuffixes))
	for i, s := range scratchSiblingSuffixes {
		out[i] = path + s
	}
	return out
}

// scratchState is what WithScratch knows about a scratch database it
// made: the live database it copied and whether it is still an
// untouched copy of it.
type scratchState struct {
	livePath string
	pristine bool
}

// scratches records the scratch databases WithScratch currently holds,
// by file path. SchemaPreview uses a pristine one as it is, instead of
// copying live a second time; SchemaDiff and SchemaPreview may empty
// and refill one, which they would refuse to do to a scratch database
// the caller supplied.
var scratches = struct {
	sync.Mutex
	m map[string]scratchState
}{m: map[string]scratchState{}}

func rememberScratch(path, livePath string) {
	scratches.Lock()
	defer scratches.Unlock()
	scratches.m[path] = scratchState{livePath: livePath, pristine: true}
}

func forgetScratch(path string) {
	scratches.Lock()
	defer scratches.Unlock()
	delete(scratches.m, path)
}

func lookupScratch(path string) (scratchState, bool) {
	scratches.Lock()
	defer scratches.Unlock()
	st, ok := scratches.m[path]
	return st, ok
}

// markScratchUsed records that a scratch WithScratch made is no longer
// an untouched copy of live.
func markScratchUsed(path string) {
	scratches.Lock()
	defer scratches.Unlock()
	if st, ok := scratches.m[path]; ok {
		st.pristine = false
		scratches.m[path] = st
	}
}
