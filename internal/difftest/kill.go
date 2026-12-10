//go:build pengoracle

package difftest

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"
)

// spillThreshold is how far the database file must have grown before
// the harness kills an up_kill run: by then SQLite has spilled
// uncommitted pages into the database file, so the rollback journal
// left behind is hot and the next opener must roll it back.
const spillThreshold = 1 << 20

// upKill runs `up` (whose pending migration must be slow), waits until
// the migration has written uncommitted pages into the database file,
// runs s.While on this side, then SIGKILLs the engine. The result
// records whether a hot journal was left behind; the steps after it
// show how the next engine recovers.
func (r *sideRunner) upKill(ctx context.Context, s *Step, res *StepResult) error {
	e, which := r.pick(s)
	res.Engine = which
	path, err := dbLocation(r.c.EffectiveDSN(), r.root)
	if err != nil {
		return err
	}
	var initial int64
	if st, err := os.Stat(path); err == nil {
		initial = st.Size()
	}
	procCh := make(chan *os.Process, 1)
	outCh := make(chan Outcome, 1)
	go func() {
		outCh <- e.Run(ctx, Invocation{
			Args:    r.engineArgs("up", s),
			Dir:     r.root,
			Timeout: 10 * time.Minute,
			Started: func(p *os.Process) { procCh <- p },
		})
	}()
	var proc *os.Process
	select {
	case proc = <-procCh:
	case o := <-outCh:
		return fmt.Errorf("engine did not start: %s", o.StartErr)
	}
	deadline := time.Now().Add(2 * time.Minute)
	spilled := false
	for !spilled {
		select {
		case o := <-outCh:
			return fmt.Errorf("up finished (exit %d) before it spilled into the database; make the migration slower: %s", o.Exit, o.Stdout)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			_ = proc.Kill()
			<-outCh
			return errors.New("up never spilled uncommitted pages into the database within 2 minutes")
		}
		st, err1 := os.Stat(path)
		js, err2 := os.Stat(path + "-journal")
		spilled = err1 == nil && err2 == nil && js.Size() > 0 && st.Size() > initial+spillThreshold
	}
	var while []StepResult
	r.inFlight = true
	defer func() { r.inFlight = false }()
	for i := range s.While {
		sub, err := r.runStep(ctx, i, &s.While[i])
		if err != nil {
			_ = proc.Kill()
			<-outCh
			return fmt.Errorf("while step %d: %w", i, err)
		}
		while = append(while, sub)
	}
	if err := proc.Kill(); err != nil {
		<-outCh
		return fmt.Errorf("kill: %w", err)
	}
	o := <-outCh
	// On Windows TerminateProcess leaves no signal, only exit status 1.
	if o.Signal == "" && runtime.GOOS != "windows" {
		return fmt.Errorf("up ended on its own (exit %d) before it was killed", o.Exit)
	}
	r.fillEngineResult(res, "up", o, true)
	js, err := os.Stat(path + "-journal")
	hot := err == nil && js.Size() > 0
	whileOut := make([]any, len(while))
	for i, w := range while {
		whileOut[i] = map[string]any{"op": w.Op, "engine_json": w.JSON, "process": w.Process}
		for k, v := range w.Invariants {
			res.Invariants[fmt.Sprintf("while[%d].%s", i, k)] = v
		}
	}
	res.JSON = map[string]any{"killed": true, "hot_journal": hot, "while": whileOut}
	return nil
}

func base64Decode(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	return string(b), err
}
