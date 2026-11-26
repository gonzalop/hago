// Command hago is a Home Assistant compatible home automation server.
package main

import (
	"fmt"
	"os"
	_ "time/tzdata" // time zones without a system zoneinfo (FROM scratch)

	"github.com/gonzalop/hago/internal/compat"
)

// Version and BuildDate are set at link time by the Makefile.
var (
	Version   = "dev"
	BuildDate = "unknown"
)

const usage = `usage: hago <command>

commands:
  version         print version information
  run [-demo] <dir>  run on config dir <dir> until interrupted
  demo <dir>      run a demo instance on config dir <dir> and stop
  check <dir>     check that hago reads and rewrites <dir>/.storage unchanged
  check-config [-json] [-fail-on-warnings] <dir>
                  validate <dir>/configuration.yaml
  migrate-check [-json] [-ha-python <venv>] <dir>
                  audit <dir> for migration readiness to hago
  bridge [-mode 0600] unix:///path.sock host:port
                  bridge a UNIX domain socket to a local TCP target
  zwave-seed [-port /dev/zwave] [-force] <config-dir> <zwave-store-dir>
                  seed zwave-js-ui settings.json from HA config entries`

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
	case "run":
		if err := runServe(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		return 0
	case "check-config":
		return runCheckConfig(args[1:], os.Stdout)
	case "migrate-check":
		return runMigrateCheck(args[1:], os.Stdout)
	case "bridge":
		if err := runBridge(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		return 0
	case "zwave-seed":
		if err := runZwaveSeed(args[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		return 0
	case "demo", "check":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, usage)
			return 2
		}
		f := runDemo
		if cmd == "check" {
			f = runCheck
		}
		if err := f(args[1]); err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, usage)
		if cmd == "help" {
			return 0
		}
		return 2
	}
}
