// Command nsgo-remote is the NSGo Remote server.
package main

import (
	"fmt"
	"io"
	"os"
)

const usage = "usage: nsgo-remote serve (--stdio | --listen ADDR)"

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

// run runs the command with args and returns its exit code.
func run(args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fmt.Fprintln(stderr, "nsgo-remote: serve is not built yet")
	return 1
}
