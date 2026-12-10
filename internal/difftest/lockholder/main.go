//go:build pengoracle

// Command lockholder holds the Go engine's cross-process lock on a
// database (sqlite.AcquireLock) for a while, so tests can check that
// another engine waits for it or times out:
//
//	lockholder <db path> <ms>
//
// It prints "held" on stdout once it holds the lock, sleeps ms
// milliseconds, releases the lock and exits 0. Errors go to stderr with
// exit status 1; bad arguments exit 2.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/2kims/peng/sqlite"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: lockholder <db path> <ms>")
		return 2
	}
	ms, err := strconv.Atoi(args[1])
	if err != nil || ms < 0 {
		fmt.Fprintf(os.Stderr, "lockholder: bad duration %q\n", args[1])
		return 2
	}
	lock, err := sqlite.AcquireLock(context.Background(), args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "lockholder: %v\n", err)
		return 1
	}
	if _, err := fmt.Println("held"); err != nil {
		_ = lock.Release()
		return 1
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
	if err := lock.Release(); err != nil {
		fmt.Fprintf(os.Stderr, "lockholder: release: %v\n", err)
		return 1
	}
	return 0
}
