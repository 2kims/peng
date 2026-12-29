package cli

import (
	"encoding/json"
	"io"
	"time"

	"github.com/2kims/peng"
)

// migrationOut is the minimal JSON shape for a migration in mutating
// responses (Up's applied list, Down's reverted entry).
type migrationOut struct {
	Version string `json:"version"`
	Name    string `json:"name"`
}

// entryOut is the JSON shape for one item in a *_status response.
// Both migrate_status and seed_status emit slices of this — the
// shape is identical for both (version, name, applied flag, when,
// duration), so we use one type.
type entryOut struct {
	Version         string    `json:"version"`
	Name            string    `json:"name"`
	Applied         bool      `json:"applied"`
	AppliedAt       time.Time `json:"applied_at,omitzero"`
	DurationMs      int64     `json:"duration_ms,omitempty"`
	ChecksumChanged bool      `json:"checksum_changed,omitempty"`
	OutOfOrder      bool      `json:"out_of_order,omitempty"`
	Unordered       bool      `json:"unordered,omitempty"`
}

// seedRunOut is the JSON shape for one item in a seed_apply response.
// It differs from entryOut by omitting AppliedAt (the run's own
// timestamp is implicit — it just happened — but Applied indicates
// whether the gate skipped the seed).
type seedRunOut struct {
	Version    string `json:"version"`
	Name       string `json:"name"`
	Applied    bool   `json:"applied"`
	DurationMs int64  `json:"duration_ms"`
}

func migrationToOut(m peng.Migration) migrationOut {
	return migrationOut{Version: m.Version, Name: m.Name}
}

func migrationsToOut(ms []peng.Migration) []migrationOut {
	out := make([]migrationOut, len(ms))
	for i, m := range ms {
		out[i] = migrationToOut(m)
	}
	return out
}

func statusesToOut(ss []peng.MigrationStatus) []entryOut {
	out := make([]entryOut, len(ss))
	for i, s := range ss {
		out[i] = entryOut{
			Version:         s.Migration.Version,
			Name:            s.Migration.Name,
			Applied:         s.Applied,
			AppliedAt:       s.AppliedAt,
			DurationMs:      s.DurationMs,
			ChecksumChanged: s.ChecksumChanged,
			OutOfOrder:      s.OutOfOrder,
			Unordered:       s.Unordered,
		}
	}
	return out
}

func seedResultsToOut(rs []peng.SeedRunResult) []seedRunOut {
	out := make([]seedRunOut, len(rs))
	for i, r := range rs {
		out[i] = seedRunOut{
			Version: r.Version, Name: r.Name,
			Applied: r.Applied, DurationMs: r.DurationMs,
		}
	}
	return out
}

func seedStatusesToOut(ss []peng.SeedStatus) []entryOut {
	out := make([]entryOut, len(ss))
	for i, s := range ss {
		out[i] = entryOut{
			Version:    s.Version,
			Name:       s.Name,
			Applied:    s.Applied,
			AppliedAt:  s.AppliedAt,
			DurationMs: s.DurationMs,
		}
	}
	return out
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
