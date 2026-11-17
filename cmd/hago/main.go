// Command hago is a Home Assistant compatible home automation server.
package main

import (
	"fmt"
	"os"

	"github.com/gonzalop/hago/internal/compat"
)

// Version and BuildDate are set at link time by the Makefile.
var (
	Version   = "dev"
	BuildDate = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	cmd := "help"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "version":
		fmt.Printf("hago %s (built %s), compatible with Home Assistant %s\n", Version, BuildDate, compat.HAVersion)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "usage: hago <command>\n\ncommands:\n  version   print version information")
		if cmd == "help" {
			return 0
		}
		return 2
	}
}
