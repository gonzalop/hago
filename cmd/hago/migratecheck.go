package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/gonzalop/hago/internal/migratecheck"
)

func runMigrateCheck(args []string, stdout io.Writer) int {
	fs := flag.NewFlagSet("migrate-check", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output JSON")
	haPython := fs.String("ha-python", "", "path to Home Assistant python interpreter or venv for live template diffing")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hago migrate-check [-json] [-ha-python <venv>] <dir>")
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	rep, err := migratecheck.Run(context.Background(), migratecheck.Options{
		Dir:      fs.Arg(0),
		HAPython: *haPython,
		Log:      log,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "hago:", err)
		return 1
	}
	if *asJSON {
		if err := rep.WriteJSON(stdout); err != nil {
			fmt.Fprintln(os.Stderr, "hago:", err)
			return 1
		}
		return 0
	}
	rep.WriteText(stdout)
	return 0
}
