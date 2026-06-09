package pg

import (
	"context"
	"hash/fnv"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SessionLocker holds a lock for the lifetime of a single
// *pgxpool.Conn. Both Lock and Unlock must be called on the same
// connection, and the connection must remain checked out from the
// pool while the lock is held.
type SessionLocker interface {
	Lock(ctx context.Context, conn *pgxpool.Conn) error
	Unlock(ctx context.Context, conn *pgxpool.Conn) error
}

// DefaultLockName is the lock identifier used by NewSessionLocker
// when no name is given.
const DefaultLockName = "gindog"

// HashName derives a deterministic int64 lock key from a name.
func HashName(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return int64(h.Sum64())
}

// PostgresSessionLocker uses pg_advisory_lock to serialize gindog
// operations against the same database. The lock is held for the
// lifetime of the *pgxpool.Conn used to acquire it.
type PostgresSessionLocker struct {
	key int64
}

// NewSessionLocker returns a locker keyed on name.
func NewSessionLocker(name string) *PostgresSessionLocker {
	return &PostgresSessionLocker{key: HashName(name)}
}

func (l *PostgresSessionLocker) Lock(ctx context.Context, conn *pgxpool.Conn) error {
	_, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", l.key)
	return err
}

func (l *PostgresSessionLocker) Unlock(ctx context.Context, conn *pgxpool.Conn) error {
	_, err := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", l.key)
	return err
}
