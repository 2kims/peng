package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// Policy selects what an opt-in Up guard does when its condition holds.
type Policy int

const (
	// PolicyOff disables the guard (the default).
	PolicyOff Policy = iota
	// PolicyError fails Up before any migration is applied.
	PolicyError
	// PolicyWarn reports the condition (see WithWarnFunc) and proceeds.
	PolicyWarn
)

// WithRequireMigrations makes Up and Status fail with a
// *MigrationsRequiredError when the migrations directory does not exist
// or holds no migrations, before the database file, its bookkeeping or
// the lock file is created. By default both are an empty set.
func WithRequireMigrations() Option {
	return func(p *Provider) error {
		p.setGuards().requireMigrations = true
		return nil
	}
}

// WithNewer selects what Up does when an applied version is above the
// highest migration on disk (an older build on a newer database): a
// *NewerDatabaseError. Applied rows below the highest migration whose
// files are gone are not "newer"; Drift reports them. With a migration
// order file, versions do not tell: the database is newer when the
// migration applied to it last is not on disk.
func WithNewer(policy Policy) Option {
	return func(p *Provider) error {
		p.setGuards().newer = policy
		return nil
	}
}

// WithChecksumChanged selects what Up does when an applied migration's
// up file no longer has the checksum recorded when it was applied: a
// *DriftError with the checksum_changed issues. Checksums cover the
// exact bytes, so a CRLF rewrite of a file is a change.
func WithChecksumChanged(policy Policy) Option {
	return func(p *Provider) error {
		p.setGuards().checksumChanged = policy
		return nil
	}
}

// WithAtomic makes Up apply every pending migration and its bookkeeping
// row in one transaction: on failure nothing is applied. A pending
// migration with the `-- peng:foreign_keys off` directive is refused
// with an *AtomicUnsupportedError before anything runs.
func WithAtomic() Option {
	return func(p *Provider) error {
		p.setGuards().atomic = true
		return nil
	}
}

// WithWarnFunc receives the errors of guards set to PolicyWarn (the
// same errors PolicyError would return). By default they are logged at
// warn level.
func WithWarnFunc(fn func(error)) Option {
	return func(p *Provider) error {
		if fn == nil {
			return fmt.Errorf("peng/sqlite: warn func must not be nil")
		}
		p.setGuards().warnFunc = fn
		return nil
	}
}

// upGuards is the state of Up's opt-in guards.
type upGuards struct {
	requireMigrations      bool
	newer, checksumChanged Policy
	atomic                 bool
	warnFunc               func(error)
}

// setGuards returns p's guard state for an option to set, creating it.
func (p *Provider) setGuards() *upGuards {
	if p.guards == nil {
		p.guards = &upGuards{}
	}
	return p.guards
}

// upGuards returns p's guard state; the zero value when none is set.
func (p *Provider) upGuards() upGuards {
	if p.guards == nil {
		return upGuards{}
	}
	return *p.guards
}

// Configure applies options to a Provider after construction, for
// callers that receive it already built (the peng CLI).
func (p *Provider) Configure(opts ...Option) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, opt := range opts {
		if err := opt(p); err != nil {
			return err
		}
	}
	return nil
}

func (p *Provider) warn(err error) {
	if fn := p.upGuards().warnFunc; fn != nil {
		fn(err)
		return
	}
	p.logger.Warn(err.Error())
}

// checkRequired implements WithRequireMigrations.
func (p *Provider) checkRequired() error {
	if !p.upGuards().requireMigrations {
		return nil
	}
	dir := p.cfg.MigrationsDir
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return &MigrationsRequiredError{Dir: dir, Missing: true}
	}
	all, err := peng.CollectMigrations(dir)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return &MigrationsRequiredError{Dir: dir}
	}
	return nil
}

// checkGuards runs WithNewer and WithChecksumChanged: an error with
// PolicyError, a warning with PolicyWarn.
func (p *Provider) checkGuards(set *order.Set, applied []peng.MigrationRecord) error {
	apply := func(policy Policy, err error) error {
		if err == nil || policy == PolicyOff {
			return nil
		}
		if policy == PolicyError {
			return err
		}
		p.warn(err)
		return nil
	}
	if err := apply(p.upGuards().newer, newerError(set, applied)); err != nil {
		return err
	}
	return apply(p.upGuards().checksumChanged, checksumError(set.Migrations, applied))
}

func newerError(set *order.Set, applied []peng.MigrationRecord) error {
	if set.HasFile {
		newer := set.Newer(applied)
		if newer == nil {
			return nil
		}
		latest := ""
		if n := len(set.Migrations); n > 0 {
			latest = set.Migrations[n-1].Version + "_" + set.Migrations[n-1].Name
		}
		return &NewerDatabaseError{Head: newer.Version, Latest: latest}
	}
	head := ""
	for _, r := range applied {
		if r.Version > head {
			head = r.Version
		}
	}
	latest, latestID := "", ""
	for _, m := range set.Migrations {
		if m.Version > latest {
			latest, latestID = m.Version, m.Version+"_"+m.Name
		}
	}
	if head == "" || head <= latest {
		return nil
	}
	return &NewerDatabaseError{Head: head, Latest: latestID}
}

func checksumError(all []peng.Migration, applied []peng.MigrationRecord) error {
	recorded := make(map[string]string, len(applied))
	for _, r := range applied {
		recorded[r.Version] = r.Checksum
	}
	var issues []peng.DriftIssue
	var ids []string
	for _, m := range all {
		rec, ok := recorded[m.Version]
		cur := hashSQL(m.UpSQL)
		if !ok || rec == "" || rec == cur {
			continue
		}
		issues = append(issues, peng.DriftIssue{
			Kind:    peng.DriftChecksumChanged,
			Version: m.Version,
			Name:    m.Name,
			Detail:  fmt.Sprintf("applied checksum %s, current file %s", shortHash(rec), shortHash(cur)),
		})
		ids = append(ids, m.Version+"_"+m.Name)
	}
	if len(issues) == 0 {
		return nil
	}
	return &DriftError{Issues: issues, msg: "peng/sqlite: applied migration(s) changed since they were applied: " + strings.Join(ids, ", ")}
}

// upAtomic applies pending in one transaction (WithAtomic). Every body
// is checked first (empty, validator, directive), in version order; a
// failure there, or an FK-off directive, stops Up before anything runs.
// BEGIN failing is reported against the first pending migration and
// COMMIT failing against the last.
func (p *Provider) upAtomic(ctx context.Context, db *sql.DB, pending []peng.Migration) error {
	if len(pending) == 0 {
		return nil
	}
	for _, m := range pending {
		wrap := func(err error) error { return fmt.Errorf("apply %s_%s: %w", m.Version, m.Name, err) }
		if isEffectivelyEmpty(m.UpSQL) {
			return wrap(fmt.Errorf("%s is empty — add SQL or `SELECT 1;` for a deliberate no-op", m.UpPath))
		}
		if err := ValidateMigrationSQL(m.UpPath, m.UpSQL); err != nil {
			return wrap(err)
		}
		mode, err := foreignKeysDirectiveMode(m.UpPath, m.UpSQL)
		if err != nil {
			return wrap(err)
		}
		switch mode {
		case fkOff:
			return &AtomicUnsupportedError{Version: m.Version, Name: m.Name, Directive: "off"}
		case fkOffStrict:
			return &AtomicUnsupportedError{Version: m.Version, Name: m.Name, Directive: "off-strict"}
		}
	}
	first, last := pending[0], pending[len(pending)-1]
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("apply %s_%s: acquire conn: %w", first.Version, first.Name, err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("apply %s_%s: begin tx: %w", first.Version, first.Name, err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range pending {
		start := time.Now()
		if _, err := tx.ExecContext(ctx, m.UpSQL); err != nil {
			return fmt.Errorf("apply %s_%s: exec up: %w", m.Version, m.Name, err)
		}
		dur := time.Since(start).Milliseconds()
		if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, dur, hashSQL(m.UpSQL)); err != nil {
			return fmt.Errorf("apply %s_%s: record applied: %w", m.Version, m.Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("apply %s_%s: commit: %w", last.Version, last.Name, err)
	}
	return nil
}
