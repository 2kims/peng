//go:build pengoracle && !race

package difftest

// raceEnabled reports a -race build: see CmdEngine.Run.
const raceEnabled = false
