// Command chroniclr records software design decisions with their context and
// hands them to coding agents when they become relevant.
package main

import (
	"os"
	"runtime/debug"

	"github.com/kawasima/chroniclr/internal/cli"
)

func main() {
	tuneGC()
	os.Exit(cli.Run(cli.OSEnv(), os.Args[1:]))
}

// tuneGC turns off proportional garbage collection for this short-lived
// process. Loading a corpus allocates far more than it keeps, and with the
// default GOGC=100 a 500-decision load runs about 60 collections, which took
// most of a hook's time. Collection still runs when the heap nears the
// memory limit, so large corpora stay bounded. GOGC or GOMEMLIMIT set in the
// environment take precedence.
func tuneGC() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(-1)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(256 << 20)
	}
}
