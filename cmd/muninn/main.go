// Command muninn gathers what the internet knows about you into a local,
// private archive. Named for Odin's raven of memory, who flies out over the
// world and brings back what it saw.
package main

import (
	"os"

	"github.com/baldur/muninn/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
