package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/2kims/peng"
)

// timestampVersionLayout is the version format peng generates by
// default (UTC, YYYYMMDDHHMMSS: 14 digits).
const timestampVersionLayout = "20060102150405"

// migrationVersionPattern is the version part of a migration file name,
// <version>_<name>.up.sql: ASCII digits only.
var migrationVersionPattern = regexp.MustCompile(`^[0-9]+$`)

// leadingVersionPattern reads the version off a file name such as
// 0003_x.down.sql, the way the migration file pattern does.
var leadingVersionPattern = regexp.MustCompile(`^([0-9]+)_`)

// versionRequest describes the migration a command is about to
// generate (squash create's baseline, adopt's baseline).
type versionRequest struct {
	// cmd prefixes error messages ("squash create", "adopt").
	cmd string
	// existing are the versions the command sees: active files, recorded
	// rows (applied and orphaned), and anything it archives or replaces.
	// Order does not matter.
	existing []string
	// explicit is the --version value; "" to generate one.
	explicit string
	// now is the clock for a timestamp version.
	now time.Time
	// timestampAboveHead makes a generated timestamp that is not above
	// the head an error (squash); adopt keeps its timestamp as is.
	timestampAboveHead bool
}

// generateVersion returns the version for a generated migration:
//
//   - --version when given, if it is ASCII digits, is not an existing
//     version and sorts after every existing one (byte order, the order
//     `up` uses). Existing covers files and recorded rows, so a project
//     that keeps counter versions (0001 … 0084) names its next one here;
//   - otherwise the UTC timestamp of now. peng generates timestamps only:
//     a zero-padded counter project moves to timestamps the first time
//     peng names a migration, which `up` accepts because a timestamp
//     sorts after every zero-padded counter.
func generateVersion(req versionRequest) (string, error) {
	head := ""
	for _, v := range req.existing {
		if v > head {
			head = v
		}
	}
	if req.explicit != "" {
		v := req.explicit
		if err := checkVersionFlag(req.cmd, v); err != nil {
			return "", err
		}
		for _, e := range req.existing {
			if e == v {
				return "", fmt.Errorf("%s: --version %s is already used by an existing migration", req.cmd, v)
			}
		}
		if head != "" && v <= head {
			return "", fmt.Errorf("%s: --version %s is not above the current head %s (versions sort byte by byte, the order `peng up` uses)", req.cmd, v, head)
		}
		return v, nil
	}
	v := req.now.UTC().Format(timestampVersionLayout)
	if req.timestampAboveHead && head != "" && v <= head {
		return "", fmt.Errorf("%s: generated version %s is not greater than current head %s; retry later, pass --version, or rename newer migrations first", req.cmd, v, head)
	}
	for _, e := range req.existing {
		if e == v {
			return "", fmt.Errorf("%s: generated version %s is already used by an existing migration; retry in a second or pass --version", req.cmd, v)
		}
	}
	return v, nil
}

// checkVersionFlag checks the shape of a --version value, so a bad one
// fails before the command opens the database.
func checkVersionFlag(cmd, v string) error {
	if v != "" && !migrationVersionPattern.MatchString(v) {
		return fmt.Errorf("%s: invalid --version %q (must be ASCII digits, as in <version>_<name>.up.sql)", cmd, v)
	}
	return nil
}

// versionsOfFiles reads the version off each file name that has one.
func versionsOfFiles(paths []string) []string {
	var out []string
	for _, p := range paths {
		if m := leadingVersionPattern.FindStringSubmatch(filepath.Base(p)); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// writeNewMigrationPair writes m with peng.WriteMigrationPair, but
// refuses to overwrite a file already there.
func writeNewMigrationPair(dir string, m peng.Migration) (peng.Migration, error) {
	for _, suffix := range []string{".up.sql", ".down.sql"} {
		path := filepath.Join(dir, m.Version+"_"+m.Name+suffix)
		if _, err := os.Lstat(path); err == nil {
			return peng.Migration{}, fmt.Errorf("%s already exists", path)
		} else if !os.IsNotExist(err) {
			return peng.Migration{}, fmt.Errorf("check %s: %w", path, err)
		}
	}
	return peng.WriteMigrationPair(dir, m)
}
