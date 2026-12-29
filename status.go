package peng

import "time"

// MigrationRecord is one row in a dialect's peng_migrations table.
// Dialect Store implementations construct and return these.
type MigrationRecord struct {
	Version    string
	Name       string
	AppliedAt  time.Time
	DurationMs int64
	// Checksum is the SHA-256 (hex) of the up.sql content at the
	// time the migration was applied. Empty for migrations applied
	// by versions of peng before checksums were tracked.
	Checksum string
}

// SeedRecord is one row in a dialect's peng_seeds table.
type SeedRecord struct {
	Version    string
	Name       string
	AppliedAt  time.Time
	DurationMs int64
}

// MigrationStatus combines a Migration with its applied state. The
// fields are dialect-agnostic; each dialect's Provider returns the
// same struct shape from its Status method.
type MigrationStatus struct {
	Migration  Migration
	Applied    bool
	AppliedAt  time.Time
	DurationMs int64

	// AppliedChecksum is the SHA-256 (hex) recorded at apply time.
	// Empty when Applied is false or when the migration predates
	// checksum tracking.
	AppliedChecksum string
	// CurrentChecksum is the SHA-256 (hex) of the current up.sql
	// content on disk.
	CurrentChecksum string
	// ChecksumChanged is true when the migration is applied and the
	// recorded checksum differs from the current file's checksum.
	// Indicates someone edited the migration after it was applied.
	ChecksumChanged bool
	// OutOfOrder is true when the migration is pending and its
	// version is older than the current head (the largest applied
	// version). Indicates a rebase or branch-merge-out-of-order
	// situation.
	//
	// With a migration order file: the migration is pending although one
	// after it in the file is applied.
	OutOfOrder bool
	// Unordered is true when the project has a migration order file and
	// this migration is not in it yet.
	Unordered bool
}

// DriftKind discriminates the drift conditions peng detects.
type DriftKind int

const (
	// DriftChecksumChanged: an applied migration's file has been
	// modified since it was applied.
	DriftChecksumChanged DriftKind = iota
	// DriftOrphaned: an applied row in peng_migrations has no
	// matching .up.sql on disk.
	DriftOrphaned
	// DriftOutOfOrder: a pending migration's version is older than
	// the current head or, with a migration order file, a migration
	// after it in the file is applied.
	DriftOutOfOrder
	// DriftOrderMismatch: a line of the migration order file has no
	// files, or its .up.sql changed since the line was added.
	DriftOrderMismatch
)

// String returns the snake_case name of the drift kind, suitable for
// JSON output and CLI status flags.
func (k DriftKind) String() string {
	switch k {
	case DriftChecksumChanged:
		return "checksum_changed"
	case DriftOrphaned:
		return "orphaned"
	case DriftOutOfOrder:
		return "out_of_order"
	case DriftOrderMismatch:
		return "order_mismatch"
	default:
		return "unknown"
	}
}

// DriftIssue is one detected drift condition.
type DriftIssue struct {
	Kind    DriftKind
	Version string
	Name    string
	Detail  string
}

// DriftReport collects every drift issue found in a single check.
// Issues is empty when no drift is detected.
type DriftReport struct {
	Issues []DriftIssue
}

// OutOfOrderPolicy controls what Provider.Up does when it discovers
// a pending migration whose version is older than the current head.
type OutOfOrderPolicy int

const (
	// OutOfOrderError (default): Up errors before applying any
	// out-of-order pendings.
	OutOfOrderError OutOfOrderPolicy = iota
	// OutOfOrderWarn: Up logs a warning and applies the migration
	// anyway. The peng_migrations row records applied_at = now()
	// so the audit trail captures the apply.
	OutOfOrderWarn
)

// SeedStatus combines a registered seed's identity (version + name)
// with its applied state. The seed's Run function is dialect-specific
// and lives in the dialect package, so it's not exposed here.
type SeedStatus struct {
	Version    string
	Name       string
	Applied    bool
	AppliedAt  time.Time
	DurationMs int64
}

// SeedRunResult describes the outcome of an ApplySeed call. Applied
// is false when a previously-applied seed was skipped (no WithForce).
type SeedRunResult struct {
	Version    string
	Name       string
	Applied    bool
	DurationMs int64
}

// ApplySeedOpts is the resolved state of zero or more
// ApplySeedOption values. Dialect packages call ResolveApplySeedOpts
// to read the resolved options rather than re-implementing the option
// pattern for each dialect.
type ApplySeedOpts struct {
	Force bool
}

// ApplySeedOption configures one or more seed applications.
type ApplySeedOption func(*ApplySeedOpts)

// WithForce makes ApplySeed / ApplyAllSeeds run a seed even when it
// has already been recorded as applied.
func WithForce() ApplySeedOption {
	return func(o *ApplySeedOpts) { o.Force = true }
}

// ResolveApplySeedOpts collapses option functions into a struct.
// Dialect packages call this on their public ApplySeed methods.
func ResolveApplySeedOpts(opts []ApplySeedOption) ApplySeedOpts {
	var o ApplySeedOpts
	for _, opt := range opts {
		opt(&o)
	}
	return o
}
