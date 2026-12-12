//go:build pengoracle && difftest_rust

package difftest

// DSN normalization on the host's path rules, Go versus Rust (r2 review
// S2). The corpus pins DSN outputs on Unix only, because its expectations
// are written once for every platform; this test needs no expectations:
// both engines get the same inputs, base directories and working
// directory, and their outputs and exit codes must be identical. On
// Windows that covers drive letters, `\` separators, drive-relative and
// rooted paths, UNC paths and `\\?\` prefixes.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	pengoracle "github.com/2kims/peng/internal/oracle"
)

func dsnPathInputs(tmp string) []string {
	in := []string{
		"app.db", "./app.db", "../up/app.db", "a/b/../c.db", "a//b.db",
		"/abs/app.db", "sqlite:app.db", "sqlite://app.db", "sqlite3://app.db",
		"file:app.db", "file:app.db?mode=rwc", "file:///abs/app.db",
		"app.db?_pragma=busy_timeout(5)", "a b.db", "%41.db", "ä.db",
		"app.db?_txlock=immediate", tmp + "/x.db", "sqlite:" + tmp + "/x.db",
	}
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(tmp)
		in = append(in,
			tmp+`\x.db`, strings.ReplaceAll(tmp, `\`, `/`)+"/x.db",
			`sqlite:`+tmp+`\x.db`, `sqlite://`+tmp+`\x.db`, `file:`+tmp+`\x.db`,
			`file:///`+strings.ReplaceAll(tmp, `\`, `/`)+`/x.db`,
			`file:/`+strings.ReplaceAll(tmp, `\`, `/`)+`/x.db?mode=rwc`,
			vol+`app.db`, vol+`..\app.db`, `\rooted.db`, `\rooted\..\x.db`,
			`..\up\app.db`, `.\app.db`, `a\b\..\c.db`, `a\\b.db`,
			`\\server\share\app.db`, `\\server\share\dir\..\app.db`, `//server/share/app.db`,
			`\\?\`+tmp+`\x.db`, `\\?\UNC\server\share\app.db`, `\\.\`+tmp+`\x.db`,
			`C:app.db`, `c:\lower\app.db`, `CON`, `NUL.db`, `app.db:stream`, `app.db.`,
			tmp+`\x.db?_pragma=busy_timeout(5)`,
		)
	}
	return in
}

func dsnPathBases(tmp string) []string {
	b := []string{"", tmp, tmp + "/sub/../base", "rel/base"}
	if runtime.GOOS == "windows" {
		b = append(b, strings.ReplaceAll(tmp, `\`, `/`), `\\?\`+tmp, `\\server\share\base`, filepath.VolumeName(tmp)+`\`)
	}
	return b
}

func TestGoVsRust_NormalizeDSNPaths(t *testing.T) {
	bin, err := fuzzBuildRust(false)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, base := range dsnPathBases(tmp) {
		for _, dsn := range dsnPathInputs(tmp) {
			args := []string{"normalize-dsn", "--dsn", dsn}
			if base != "" {
				args = append(args, "--base-dir", base)
			}
			var gout, gerr bytes.Buffer
			gcode := pengoracle.Run(args, nil, &gout, &gerr)
			cmd := exec.Command(bin, args...)
			cmd.Dir = cwd
			var rout, rerr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &rout, &rerr
			rcode := 0
			if err := cmd.Run(); err != nil {
				ee, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("%q: %v", args, err)
				}
				rcode = ee.ExitCode()
			}
			n++
			if gcode != rcode || gout.String() != rout.String() {
				t.Errorf("normalize-dsn %q base %q:\n  go   (exit %d): %s\n  rust (exit %d): %s",
					dsn, base, gcode, strings.TrimSpace(gout.String()), rcode, strings.TrimSpace(rout.String()))
			}
		}
	}
	t.Logf("%d DSN and base-dir pairs on %s", n, runtime.GOOS)
}
