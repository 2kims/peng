package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A fake peng-lint on PATH records its arguments and exits with the code
// the test asks for.
func fakePengLint(t *testing.T, code string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake peng-lint is a shell script")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + out + "\nexit " + code + "\n"
	if err := os.WriteFile(filepath.Join(dir, "peng-lint"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return out
}

func TestLintPassesArgumentsAndExitCode(t *testing.T) {
	for _, code := range []string{"0", "1", "2"} {
		out := fakePengLint(t, code)
		err := Dispatch(context.Background(), []string{"lint", "--since", "origin/main", "db dir"})
		var exit *ExitCodeError
		switch {
		case code == "0" && err != nil:
			t.Fatalf("exit 0: %v", err)
		case code != "0" && (!errors.As(err, &exit) || exit.Code != int(code[0]-'0')):
			t.Fatalf("exit %s: got %v", code, err)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if want := "--since\norigin/main\ndb dir\n"; string(got) != want {
			t.Fatalf("args %q, want %q", got, want)
		}
	}
}

func TestLintWithoutPengLint(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := Dispatch(context.Background(), []string{"lint"})
	if err == nil || !strings.Contains(err.Error(), "peng-lint, which was not found") {
		t.Fatalf("got %v", err)
	}
}
