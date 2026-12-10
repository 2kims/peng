package conformance

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// TestRecorder_StopsCaseAndRecordsFailures checks the recording machinery
// itself: Fatalf ends the case, panics are recorded, and a clean case
// records nothing.
func TestRecorder_StopsCaseAndRecordsFailures(t *testing.T) {
	d := Dialect{
		Name:        "fake",
		NewDatabase: func(testing.TB) string { return "fake" },
	}
	reached := false
	fails := runRecorded(t, d, caseDef{name: "fatal", fn: func(e *env) {
		e.r.Fatalf("stop here")
		reached = true
	}})
	if len(fails) != 1 || !strings.Contains(fails[0], "stop here") || reached {
		t.Errorf("Fatalf: fails = %q, code after Fatalf reached = %v", fails, reached)
	}
	fails = runRecorded(t, d, caseDef{name: "panic", fn: func(e *env) {
		panic("boom")
	}})
	if len(fails) != 1 || !strings.Contains(fails[0], "panic") {
		t.Errorf("panic: fails = %q", fails)
	}
	fails = runRecorded(t, d, caseDef{name: "errorf", fn: func(e *env) {
		e.check(false, "first")
		e.check(true, "never")
		e.check(false, "second")
	}})
	if len(fails) != 2 {
		t.Errorf("Errorf: fails = %q, want 2", fails)
	}
	fails = runRecorded(t, d, caseDef{name: "clean", fn: func(e *env) { e.check(true, "never") }})
	if len(fails) != 0 {
		t.Errorf("clean case recorded %q", fails)
	}
}

// runRecorded runs one case against d with a recording reporter and
// returns the failures it recorded. Database setup goes through the
// real t (so infrastructure failures fail the test for real); its
// cleanups run when the case ends, so databases do not pile up.
func runRecorded(t *testing.T, d Dialect, c caseDef) []string {
	t.Helper()
	tb := &scopedTB{T: t}
	defer tb.runCleanups()
	rec := &recorder{}
	runCase(tb, rec, d, c)
	return rec.failures()
}

// recorder is a fake test reporter: it records failures instead of
// failing a test.
type recorder struct {
	mu    sync.Mutex
	fails []string
}

func (r *recorder) Helper() {}

func (r *recorder) Logf(string, ...any) {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fails = append(r.fails, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	panic(stopCase{})
}

func (r *recorder) recordPanic(v any, stack []byte) {
	r.Errorf("panic: %v\n%s", v, stack)
}

func (r *recorder) failures() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.fails...)
}

// scopedTB is the real *testing.T with Cleanup scoped to one case.
type scopedTB struct {
	*testing.T
	mu       sync.Mutex
	cleanups []func()
}

func (s *scopedTB) Cleanup(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanups = append(s.cleanups, f)
}

func (s *scopedTB) runCleanups() {
	s.mu.Lock()
	fs := s.cleanups
	s.cleanups = nil
	s.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		fs[i]()
	}
}
