package pg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// WithAutoScratch creates a temporary database on the same Postgres
// server as liveDSN, calls fn with the new database's DSN, then
// drops the database on return — even if fn errors. The
// "maintenance" connection (used to run CREATE DATABASE and DROP
// DATABASE) is opened against the conventional "postgres" database
// on the same server using the same credentials as liveDSN.
//
// Requires the role authenticated by liveDSN to have CREATEDB
// privilege. Postgres on Docker / testcontainers / homebrew gives
// this by default; managed services like RDS / Cloud SQL may need
// an explicit GRANT.
//
// The scratch database is named peng_diff_<unix>_<rand>, easy to
// identify and clean up manually if a peng run crashes before the
// defer fires.
//
// liveDSN must be a URL-style DSN (postgres://...). Keyword-style
// DSNs (host=... dbname=...) are not supported by this helper —
// pass --scratch-dsn explicitly when using one.
func WithAutoScratch(ctx context.Context, liveDSN string, fn func(scratchDSN string) error) (retErr error) {
	u, err := url.Parse(liveDSN)
	if err != nil {
		// The parse error quotes the DSN, password included.
		return fmt.Errorf("auto-scratch: the live DSN is not a valid URL (is a special character in the password not percent-encoded?)")
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return fmt.Errorf("auto-scratch: live DSN must use postgres:// or postgresql:// scheme (got %q) — pass --scratch-dsn explicitly when using keyword DSNs", u.Scheme)
	}

	scratchName := generateScratchName()

	// Maintenance DSN: same server, "postgres" database.
	maintU := *u
	maintU.Path = "/postgres"
	maintDSN := maintU.String()

	// Scratch DSN: same server, the new database.
	scratchU := *u
	scratchU.Path = "/" + scratchName
	scratchDSN := scratchU.String()

	maintPool, err := pgxpool.New(ctx, maintDSN)
	if err != nil {
		return fmt.Errorf("auto-scratch: connect to maintenance db: %w", err)
	}
	defer maintPool.Close()

	if _, err := maintPool.Exec(ctx, fmt.Sprintf("CREATE DATABASE %q", scratchName)); err != nil {
		return fmt.Errorf("auto-scratch: create scratch database %q: %w", scratchName, err)
	}

	// Drop the scratch database on the way out, even if fn failed or
	// ctx was cancelled: cleanup gets its own short-lived context so a
	// cancelled request doesn't leave the database behind. A drop
	// failure is reported only when fn itself succeeded.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		// Best effort: kill any lingering connections to scratch
		// (pg refuses DROP DATABASE with active connections).
		_, _ = maintPool.Exec(cleanupCtx,
			`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			scratchName,
		)
		if _, err := maintPool.Exec(cleanupCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %q", scratchName)); err != nil && retErr == nil {
			retErr = fmt.Errorf("auto-scratch: drop scratch database %q: %w", scratchName, err)
		}
	}()

	return fn(scratchDSN)
}

// generateScratchName returns a unique scratch database name with a
// recognizable prefix. The timestamp + 8 hex chars of randomness make
// collisions vanishingly unlikely and let humans grep for orphans.
func generateScratchName() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("peng_diff_%d_%s", time.Now().Unix(), hex.EncodeToString(b[:]))
}
