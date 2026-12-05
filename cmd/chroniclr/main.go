// Command chroniclr records software design decisions with their context and
// hands them to coding agents when they become relevant.
package main

import (
	"os"

	"github.com/kawasima/chroniclr/internal/cli"
)

func main() {
	os.Exit(cli.Run(cli.OSEnv(), os.Args[1:]))
}
