// Command lockprobe takes or tests peng's sidecar lock the way the Go
// engine does (gofrs/flock), for lock interop tests with the Rust engine.
//
//	lockprobe <sidecar> try        prints "locked" or "busy"
//	lockprobe <sidecar> hold-ms N  takes the lock, prints "held", sleeps N ms
package main

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/gofrs/flock"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: lockprobe <sidecar> try|hold-ms N")
		os.Exit(2)
	}
	l := flock.New(os.Args[1]) // exactly as sqlite/lock.go does
	switch os.Args[2] {
	case "try":
		ok, err := l.TryLock()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if ok {
			fmt.Println("locked")
		} else {
			fmt.Println("busy")
		}
	case "hold-ms":
		ms, err := strconv.Atoi(os.Args[3])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if err := l.Lock(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("held")
		time.Sleep(time.Duration(ms) * time.Millisecond)
	default:
		os.Exit(2)
	}
}
